package automation

import (
	"encoding/json"
	"slices"
	"time"
)

// VariableMutation is a command from an authenticated caller. The store
// validates its inputs and checks the principal's namespace permissions.
type VariableMutation struct {
	Operation        VariableOperation
	Principal        string
	Namespace        string
	Key              string
	Value            VariableValue
	TTL              time.Duration
	ExpectedRevision uint64
	Delta            int64
	// Collection operations opt into CAS explicitly, including revision zero.
	CheckRevision bool
	Capacity      int
	WindowSeconds int
}

type VariableMutationResult struct {
	Value   Variable
	Applied bool
	Popped  json.RawMessage
	Err     error
}

func (v *Variables) ApplyMutation(m VariableMutation) (result VariableMutationResult) {
	switch m.Operation {
	case VariableChangeSet:
		result.Value, result.Err = v.Set(m.Principal, m.Namespace, m.Key, m.Value, m.TTL)
		result.Applied = result.Err == nil
	case VariableChangeCAS:
		result.Value, result.Applied, result.Err = v.CompareAndSwap(m.Principal, m.Namespace, m.Key, m.ExpectedRevision, m.Value, m.TTL)
	case VariableChangeIncrement:
		result.Value, result.Err = v.Increment(m.Principal, m.Namespace, m.Key, m.Delta, m.TTL)
		result.Applied = result.Err == nil
	case VariableChangeDelete:
		result.Applied, result.Err = v.Delete(m.Principal, m.Namespace, m.Key)
	default:
		if m.Operation.IsCollection() {
			return v.updateCollection(m)
		}
		result.Err = ErrInvalidKey
	}
	return result
}

// ApplyPersistentBatch stages commands in order under the store lock. Reads,
// notifications and consumers can only see the resulting committed state.
// A failed commit discards the entire staged state and every staged result.
// The caller bounds the batch size and serializes its consumers.
func (v *Variables) ApplyPersistentBatch(commands []VariableMutation) []VariableMutationResult {
	results := make([]VariableMutationResult, len(commands))
	if len(commands) == 0 {
		return results
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.commit == nil {
		for i := range commands {
			results[i] = VariableMutationResult{Err: ErrHistoryUnavailable}
		}
		return results
	}
	v.advance()
	draft := v.copyForBatch()
	for i, command := range commands {
		results[i] = draft.ApplyMutation(command)
	}
	if draft.revision == v.revision {
		return results
	}
	draft.commit = v.commit
	if err := draft.commitChange(VariableChange{}, nil, draft.historySince); err != nil {
		for i := range commands {
			results[i] = VariableMutationResult{Err: err}
		}
		return results
	}
	// Transfer ownership only after the commit. Existing subscriptions keep
	// their epoch and are woken once for all newly visible changes.
	draft.store.now = v.store.now
	v.store = draft.store
	v.currentTime, v.revision = draft.currentTime, draft.revision
	v.history = draft.history
	v.historyHead, v.historyCount, v.historyBytes = draft.historyHead, draft.historyCount, draft.historyBytes
	for namespace, next := range draft.historyScopes {
		current := v.historyScope(namespace)
		if current.latest != next.latest || current.pruned != next.pruned {
			current.latest, current.pruned = next.latest, next.pruned
			current.notify()
		}
	}
	return results
}

// The private store and ring use immutable payloads. Copy their mutable index
// and entry metadata and share the existing byte slices until a write replaces
// them. A batch has one expiry boundary and never owns any observation channel.
func (v *Variables) copyForBatch() *Variables {
	now := v.currentTime
	draft := &Variables{
		limits:        v.limits,
		namespaces:    v.namespaces,
		now:           func() time.Time { return now },
		currentTime:   now,
		revision:      v.revision,
		history:       slices.Clone(v.history),
		historyHead:   v.historyHead,
		historyCount:  v.historyCount,
		historyBytes:  v.historyBytes,
		historyScopes: make(map[string]*variableHistoryScope, len(v.historyScopes)),
		historySince:  v.historySince,
	}
	for namespace, scope := range v.historyScopes {
		draft.historyScopes[namespace] = &variableHistoryScope{latest: scope.latest, pruned: scope.pruned}
	}
	entries := v.store.expiring
	draft.store = &Store{
		limits:   v.store.limits,
		now:      draft.now,
		entries:  make(map[storeKey]*storeEntry, len(entries)),
		expiring: make(expirationQueue, len(entries)),
		bytes:    v.store.bytes,
	}
	for i, entry := range entries {
		next := *entry
		draft.store.entries[entry.key] = &next
		draft.store.expiring[i] = &next
	}
	return draft
}
