package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"slices"

	"streambridge/internal/jsonvalue"
)

const (
	VariableSetAdd    VariableOperation = "set_add"
	VariableSetRemove VariableOperation = "set_remove"
	VariableQueuePush VariableOperation = "queue_push"
	VariableQueuePop  VariableOperation = "queue_pop"
	VariableRingPush  VariableOperation = "ring_push"
	VariableWindowAdd VariableOperation = "window_add"

	maxCollectionItems = 300
)

var (
	ErrVariableCollection = errors.New("invalid variable collection, item or limits")
	ErrVariableFull       = errors.New("variable collection is full")
	ErrVariableConflict   = errors.New("variable revision conflict")
	ErrVariableClock      = errors.New("variable window contains future samples")
)

func (op VariableOperation) IsCollection() bool {
	return op.collectionType() != ""
}

func (op VariableOperation) collectionType() VariableType {
	switch op {
	case VariableSetAdd, VariableSetRemove, VariableQueuePush, VariableQueuePop, VariableRingPush:
		return VariableArray
	case VariableWindowAdd:
		return VariableObject
	}
	return ""
}

// ValidateCollection checks a fixed workflow declaration or a single event.
// The live value, CAS and combined byte budget are checked under the store lock.
func (l VariableLimits) ValidateCollection(m VariableMutation) error {
	_, err := l.prepareCollection(m)
	return err
}

func (l VariableLimits) prepareCollection(m VariableMutation) (VariableValue, error) {
	if !variableName(m.Namespace) || !variableName(m.Key) {
		return VariableValue{}, ErrInvalidKey
	}
	if m.TTL <= 0 || m.TTL > l.MaxTTL {
		return VariableValue{}, ErrVariableTTL
	}
	if !m.Operation.IsCollection() || m.Delta != 0 || !m.CheckRevision && m.ExpectedRevision != 0 {
		return VariableValue{}, ErrVariableCollection
	}
	if m.Operation == VariableQueuePop || m.Operation == VariableSetRemove {
		if m.Capacity != 0 {
			return VariableValue{}, ErrVariableCollection
		}
	} else if m.Capacity < 1 || m.Capacity > maxCollectionItems {
		return VariableValue{}, ErrVariableCollection
	}
	if m.Operation == VariableWindowAdd {
		if m.WindowSeconds < 1 || m.WindowSeconds > 86400 {
			return VariableValue{}, ErrVariableCollection
		}
	} else if m.WindowSeconds != 0 {
		return VariableValue{}, ErrVariableCollection
	}
	if m.Operation == VariableQueuePop {
		if m.Value.Type != "" || m.Value.JSON != nil {
			return VariableValue{}, ErrVariableCollection
		}
		return VariableValue{}, nil
	}
	item, err := l.prepare(m.Namespace, m.Key, m.Value, m.TTL)
	if err != nil {
		return VariableValue{}, err
	}
	switch m.Operation {
	case VariableWindowAdd:
		if item.Type != VariableNumber || !jsonvalue.ValidNumber(item.JSON) {
			return VariableValue{}, ErrVariableCollection
		}
	case VariableSetAdd, VariableSetRemove:
		if _, err := setKey(item.JSON); err != nil {
			return VariableValue{}, err
		}
	}
	return item, nil
}

func (v *Variables) updateCollection(m VariableMutation) VariableMutationResult {
	if err := v.authorize(m.Principal, m.Namespace, m.Key, VariableReadWrite); err != nil {
		return VariableMutationResult{Err: err}
	}
	item, err := v.limits.prepareCollection(m)
	if err != nil {
		return VariableMutationResult{Err: err}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	current, exists := v.read(m.Namespace, m.Key)
	if m.CheckRevision && current.Revision != m.ExpectedRevision {
		return VariableMutationResult{Err: ErrVariableConflict}
	}
	next := VariableValue{Type: m.Operation.collectionType()}
	if exists && current.Type != next.Type {
		return VariableMutationResult{Err: ErrVariableType}
	}
	var popped json.RawMessage
	if m.Operation == VariableWindowAdd {
		next.JSON, err = appendWindow(current.JSON, item.JSON, m.Capacity, m.WindowSeconds, v.currentTime.UnixMilli())
	} else {
		next.JSON, popped, err = updateArray(m.Operation, current.JSON, item.JSON, m.Capacity)
	}
	if err != nil {
		return VariableMutationResult{Err: err}
	}
	if next.JSON == nil {
		// A duplicate, absent member or empty pop never renews the key's TTL.
		return VariableMutationResult{Value: cloneVariable(current)}
	}
	written, err := v.write(m.Namespace, m.Key, next, m.TTL, m.Operation)
	if err != nil {
		return VariableMutationResult{Err: err}
	}
	return VariableMutationResult{Value: written, Applied: true, Popped: popped}
}

// Elements are copied by the decoder. Reassemble their compact JSON directly
// so a queue preserves exact decimals, escape sequences and nested objects.
func updateArray(op VariableOperation, current, item json.RawMessage, capacity int) (json.RawMessage, json.RawMessage, error) {
	var items []json.RawMessage
	if current != nil {
		decoder := json.NewDecoder(bytes.NewReader(current))
		if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
			return nil, nil, ErrVariableCollection
		}
		for decoder.More() {
			var value json.RawMessage
			if len(items) == maxCollectionItems || decoder.Decode(&value) != nil {
				return nil, nil, ErrVariableCollection
			}
			items = append(items, value)
		}
	}
	var popped json.RawMessage
	switch op {
	case VariableQueuePop:
		if len(items) == 0 {
			return nil, nil, nil
		}
		popped, items = items[0], items[1:]
	case VariableRingPush:
		items = append(items[max(0, len(items)-capacity+1):], item)
	case VariableSetAdd, VariableSetRemove:
		index, err := setIndex(items, item)
		if err != nil {
			return nil, nil, err
		}
		if op == VariableSetRemove {
			if index < 0 {
				return nil, nil, nil
			}
			items = slices.Delete(items, index, index+1)
			break
		}
		if index >= 0 {
			return nil, nil, nil
		}
		fallthrough
	case VariableQueuePush:
		if len(items) >= capacity {
			return nil, nil, ErrVariableFull
		}
		items = append(items, item)
	}
	out := make([]byte, 0, len(current)+len(item)+2)
	out = append(out, '[')
	for i, value := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, value...)
	}
	out = append(out, ']')
	if !json.Valid(out) {
		return nil, nil, ErrVariableJSON
	}
	return out, popped, nil
}

// Distinguish JSON strings from numeric canonical forms. Only scalar members
// with the same exact numeric value (for example 1 and 1e0) compare equal.
type numericSetKey string

func setKey(data []byte) (any, error) {
	value, err := readWorkflowScalar(data)
	if err != nil {
		return nil, ErrVariableCollection
	}
	if n, ok := value.(*big.Rat); ok {
		return numericSetKey(n.RatString()), nil
	}
	return value, nil
}

func setIndex(items []json.RawMessage, item json.RawMessage) (int, error) {
	key, err := setKey(item)
	if err != nil {
		return -1, err
	}
	index := -1
	seen := make(map[any]bool, len(items))
	for i, value := range items {
		k, err := setKey(value)
		if err != nil || seen[k] {
			return -1, ErrVariableCollection
		}
		seen[k] = true
		if k == key {
			index = i
		}
	}
	return index, nil
}
