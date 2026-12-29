package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"streambridge/internal/jsonvalue"
)

// WorkflowHysteresis uses an exact event number and a fixed Boolean state key.
// Enter high at High and clear at Low. Between thresholds, retain the state.
type WorkflowHysteresis struct {
	Namespace  string          `json:"namespace"`
	Key        string          `json:"key"`
	Path       string          `json:"path"`
	High       json.RawMessage `json:"high"`
	Low        json.RawMessage `json:"low"`
	TTLSeconds int             `json:"ttl_seconds"`
}

type workflowHysteresisPlan struct {
	path      []string
	low, high *big.Rat
}

type WorkflowHysteresisZone uint8

const (
	hysteresisHold WorkflowHysteresisZone = iota
	hysteresisCold
	hysteresisHot
)

func (zone WorkflowHysteresisZone) next(previous bool) bool {
	return zone == hysteresisHot || zone == hysteresisHold && previous
}

// WorkflowHysteresisResolver returns the previous Boolean state. A live
// resolver commits zone.next(previous) atomically. Simulations and replays
// supply their own previous state without opening or changing the live store.
type WorkflowHysteresisResolver func(id string, spec WorkflowHysteresis, zone WorkflowHysteresisZone) (bool, error)

func compileWorkflowHysteresis(spec WorkflowHysteresis) (*workflowHysteresisPlan, error) {
	path, err := parseWorkflowPath(spec.Path)
	low, validLow := jsonvalue.Number(string(bytes.TrimSpace(spec.Low)))
	high, validHigh := jsonvalue.Number(string(bytes.TrimSpace(spec.High)))
	if err != nil || !validLow || !validHigh || low.Cmp(high) >= 0 || spec.TTLSeconds < 1 || spec.TTLSeconds > int((24*time.Hour)/time.Second) {
		return nil, errors.New("滞回需要有效事件指针、严格小于高阈值的低阈值和 1–86400 秒 TTL")
	}
	return &workflowHysteresisPlan{path: path, low: low, high: high}, nil
}

func (p *workflowHysteresisPlan) evaluate(payload []byte) (WorkflowHysteresisZone, error) {
	// Reserve room for the projection before a live resolver may commit.
	if len(payload) > workflowGraphEventLimit-48 {
		return hysteresisHold, errors.New("滞回事件包装超过载荷限制")
	}
	raw, exists := workflowLookup(payload, p.path)
	value, valid := jsonvalue.Number(string(bytes.TrimSpace(raw)))
	if !exists || !valid {
		return hysteresisHold, errors.New("滞回事件字段需要有界 JSON 数字")
	}
	switch {
	case value.Cmp(p.high) >= 0:
		return hysteresisHot, nil
	case value.Cmp(p.low) <= 0:
		return hysteresisCold, nil
	default:
		return hysteresisHold, nil
	}
}

func projectWorkflowHysteresis(event []byte, previous bool, zone WorkflowHysteresisZone) []byte {
	hot := zone.next(previous)
	edge := "steady"
	switch {
	case !previous && hot:
		edge = "raised"
	case previous && !hot:
		edge = "cleared"
	}
	// walk has already validated this JSON. Copy the bytes as provided and
	// append bounded metadata without re-escaping the embedded event.
	result := make([]byte, 0, len(event)+48)
	result = append(result, `{"event":`...)
	result = append(result, event...)
	result = append(result, `,"hot":`...)
	if hot {
		result = append(result, "true"...)
	} else {
		result = append(result, "false"...)
	}
	result = append(result, `,"edge":"`...)
	result = append(result, edge...)
	return append(result, `"}`...)
}

// UpdateHysteresis observes expiry, derives the next Boolean and refreshes the
// TTL under one store lock. It commits with the usual capacity, revision and
// persistence rules and adds no timers or state beyond the selected variable.
func (v *Variables) UpdateHysteresis(principal, namespace, key string, zone WorkflowHysteresisZone, ttl time.Duration) (Variable, bool, error) {
	if err := v.authorize(principal, namespace, key, VariableReadWrite); err != nil {
		return Variable{}, false, err
	}
	if ttl <= 0 || ttl > v.limits.MaxTTL {
		return Variable{}, false, ErrVariableTTL
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	current, exists := v.read(namespace, key)
	if exists && current.Type != VariableBool {
		return Variable{}, false, ErrVariableType
	}
	previous := exists && current.JSON[0] == 't'
	raw := json.RawMessage("false")
	if zone.next(previous) {
		raw = json.RawMessage("true")
	}
	value := VariableValue{Type: VariableBool, JSON: raw}
	result, err := v.write(namespace, key, value, ttl, VariableChangeCAS)
	return result, previous, err
}
