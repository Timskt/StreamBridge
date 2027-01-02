package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"streambridge/internal/jsonvalue"
)

const (
	AppearanceConditionMaxDepth = 4
	AppearanceConditionMaxNodes = 16
)

// AppearanceCondition is one comparison, a group of comparisons, or a negation.
// Value is literal text for equality and a JSON decimal for numeric ordering.
type AppearanceCondition struct {
	Key      string                `yaml:"key,omitempty" json:"key,omitempty"`
	Operator string                `yaml:"operator,omitempty" json:"operator,omitempty"`
	Value    string                `yaml:"value,omitempty" json:"value,omitempty"`
	All      []AppearanceCondition `yaml:"all,omitempty" json:"all,omitempty"`
	Any      []AppearanceCondition `yaml:"any,omitempty" json:"any,omitempty"`
	Not      *AppearanceCondition  `yaml:"not,omitempty" json:"not,omitempty"`
}

type appearanceJoin uint8

const (
	appearanceCompare appearanceJoin = iota
	appearanceAll
	appearanceAny
	appearanceNot
)

type appearanceTruth int8

const (
	appearanceFalse   appearanceTruth = -1
	appearanceUnknown appearanceTruth = 0
	appearanceTrue    appearanceTruth = 1
)

type appearancePredicate struct {
	join     appearanceJoin
	key      string
	operator string
	value    string
	operand  *big.Rat
	children []appearancePredicate
}

// Compile returns a detached comparison plan shared by appearance rules and
// virtual playlist items. A caller may update its draft after compilation.
func (condition *AppearanceCondition) Compile() (*AppearancePlan, error) {
	if condition == nil {
		return nil, errors.New("missing variable condition")
	}
	remaining := AppearanceConditionMaxNodes
	snapshot, predicate, err := compileAppearanceCondition(*condition, 1, &remaining)
	if err != nil {
		return nil, err
	}
	plan := &AppearancePlan{Rule: AppearanceRule{Mode: "variable", Variable: &snapshot}, condition: &predicate}
	snapshot.visitKeys(func(key string) { plan.variableKeys = append(plan.variableKeys, key) })
	slices.Sort(plan.variableKeys)
	plan.variableKeys = slices.Compact(plan.variableKeys)
	return plan, nil
}

func compileAppearanceCondition(condition AppearanceCondition, depth int, remaining *int) (AppearanceCondition, appearancePredicate, error) {
	var predicate appearancePredicate
	if depth > AppearanceConditionMaxDepth || *remaining == 0 {
		return condition, predicate, errors.New("appearance condition allows at most 4 levels and 16 nodes")
	}
	*remaining = *remaining - 1
	if condition.All == nil && condition.Any == nil && condition.Not == nil {
		operand, err := condition.compile()
		predicate = appearancePredicate{key: condition.Key, operator: condition.Operator, value: condition.Value, operand: operand}
		return condition, predicate, err
	}
	if condition.Key != "" || condition.Operator != "" || condition.Value != "" ||
		condition.All != nil && (condition.Any != nil || condition.Not != nil) || condition.Any != nil && condition.Not != nil {
		return condition, predicate, errors.New("appearance condition must be one comparison, all, any or not")
	}
	var children []AppearanceCondition
	switch {
	case condition.All != nil:
		predicate.join, children = appearanceAll, condition.All
	case condition.Any != nil:
		predicate.join, children = appearanceAny, condition.Any
	default:
		predicate.join, children = appearanceNot, []AppearanceCondition{*condition.Not}
	}
	if len(children) == 0 || len(children) > *remaining {
		return condition, predicate, errors.New("appearance condition groups require 1-15 children within the node limit")
	}
	snapshot := make([]AppearanceCondition, len(children))
	predicate.children = make([]appearancePredicate, len(children))
	for i, child := range children {
		var err error
		snapshot[i], predicate.children[i], err = compileAppearanceCondition(child, depth+1, remaining)
		if err != nil {
			return condition, predicate, err
		}
	}
	switch predicate.join {
	case appearanceAll:
		condition.All = snapshot
	case appearanceAny:
		condition.Any = snapshot
	case appearanceNot:
		condition.Not = &snapshot[0]
	}
	return condition, predicate, nil
}

func (c AppearanceCondition) compile() (*big.Rat, error) {
	namespace, key, _ := strings.Cut(c.Key, ":")
	if !slices.Contains(VariableNamespaces(), namespace) || key == "" || len(key) > 128 ||
		!utf8.ValidString(key) || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return nil, errors.New("appearance variable key must use a configured namespace and bounded key")
	}
	if len(c.Value) > 256 || !utf8.ValidString(c.Value) || strings.IndexByte(c.Value, 0) >= 0 {
		return nil, errors.New("appearance condition value must be 0-256 UTF-8 bytes without NUL")
	}
	switch c.Operator {
	case "exists":
		if c.Value != "" {
			return nil, errors.New("appearance exists condition does not use a value")
		}
	case "eq", "ne":
	case "gt", "ge", "lt", "le":
		value, ok := jsonvalue.Number(c.Value)
		if !ok {
			return nil, errors.New("appearance ordering condition requires a bounded JSON number")
		}
		return value, nil
	default:
		return nil, errors.New("unsupported appearance condition operator")
	}
	return nil, nil
}

func (c *AppearanceCondition) visitKeys(yield func(string)) {
	remaining := AppearanceConditionMaxNodes
	var visit func(*AppearanceCondition, int)
	visit = func(node *AppearanceCondition, depth int) {
		if node == nil || depth > AppearanceConditionMaxDepth || remaining == 0 {
			return
		}
		remaining--
		if node.Key != "" {
			yield(node.Key)
		}
		if depth == AppearanceConditionMaxDepth {
			return
		}
		visit(node.Not, depth+1)
		for _, children := range [][]AppearanceCondition{node.All, node.Any} {
			for i := range children {
				if remaining == 0 {
					return
				}
				visit(&children[i], depth+1)
			}
		}
	}
	visit(c, 1)
}

// VariableKeys is the plan's sorted, deduplicated list of condition references.
// The returned slice is read-only and may be retained with the plan.
func (p *AppearancePlan) VariableKeys() []string { return p.variableKeys }

// MatchesVariable evaluates a comparison against one JSON value. It preserves
// the original single-comparison API. Use MatchesVariables for groups.
func (p *AppearancePlan) MatchesVariable(raw []byte) bool {
	return p.condition != nil && p.condition.join == appearanceCompare && p.condition.compare(raw) == appearanceTrue
}

// MatchesVariables evaluates against current values. A nil or empty value
// represents a missing or expired variable, which cannot satisfy a negation.
func (p *AppearancePlan) MatchesVariables(lookup func(string) []byte) bool {
	if p.condition == nil || lookup == nil {
		return false
	}
	result, _ := p.condition.evaluate(func(key string) ([]byte, time.Time) { return lookup(key), time.Time{} })
	return result == appearanceTrue
}

// MatchUntil returns the exclusive expiry of a currently true condition. A
// missing, expired or indeterminate term cannot by itself enable playback.
// With no variable writes, expiry can only turn a known result into unknown.
func (p *AppearancePlan) MatchUntil(now time.Time, lookup func(string) ([]byte, time.Time)) time.Time {
	if p.condition != nil && lookup != nil {
		result, until := p.condition.evaluate(func(key string) ([]byte, time.Time) {
			value, expires := lookup(key)
			if !now.Before(expires) {
				return nil, time.Time{}
			}
			return value, expires
		})
		if result == appearanceTrue {
			return until
		}
	}
	return time.Time{}
}

func (p *appearancePredicate) evaluate(lookup func(string) ([]byte, time.Time)) (appearanceTruth, time.Time) {
	switch p.join {
	case appearanceAll, appearanceAny:
		result, decisive := appearanceTrue, appearanceFalse
		if p.join == appearanceAny {
			result, decisive = appearanceFalse, appearanceTrue
		}
		var until time.Time
		for i := range p.children {
			value, expiry := p.children[i].evaluate(lookup)
			switch {
			case value == decisive:
				// ANY holds through its last true operand. A false ALL
				// likewise holds through its last false operand, even in NOT.
				if expiry.IsZero() {
					return decisive, expiry
				}
				if result != decisive || expiry.After(until) {
					result, until = decisive, expiry
				}
			case result == decisive:
				continue
			case value == appearanceUnknown:
				result = appearanceUnknown
			case until.IsZero() || expiry.Before(until):
				until = expiry
			}
		}
		return result, until
	case appearanceNot:
		value, until := p.children[0].evaluate(lookup)
		return -value, until
	default:
		value, until := lookup(p.key)
		return p.compare(value), until
	}
}

func (p *appearancePredicate) compare(raw []byte) appearanceTruth {
	if len(raw) > 4096 || !utf8.Valid(raw) || !json.Valid(raw) {
		return appearanceUnknown
	}
	if p.operator == "exists" {
		return appearanceTrue
	}
	raw = bytes.TrimSpace(raw)
	if raw[0] == 'n' || raw[0] == '[' || raw[0] == '{' {
		return appearanceUnknown
	}
	if p.operator == "eq" || p.operator == "ne" {
		text := string(raw)
		if raw[0] == '"' && json.Unmarshal(raw, &text) != nil {
			return appearanceUnknown
		}
		return appearanceResult((text == p.value) == (p.operator == "eq"))
	}
	value, ok := jsonvalue.Number(string(raw))
	if !ok {
		return appearanceUnknown
	}
	order := value.Cmp(p.operand)
	switch p.operator {
	case "gt":
		return appearanceResult(order > 0)
	case "ge":
		return appearanceResult(order >= 0)
	case "lt":
		return appearanceResult(order < 0)
	default:
		return appearanceResult(order <= 0)
	}
}

func appearanceResult(matches bool) appearanceTruth {
	if matches {
		return appearanceTrue
	}
	return appearanceFalse
}
