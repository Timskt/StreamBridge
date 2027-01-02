package automation

import (
	"bytes"
	"encoding/binary"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// Old snapshots contain only the live state and revision watermark. Only
// explicitly opted-in namespaces may include changes, including past values.
type VariableSnapshot struct {
	Revision          uint64                  `json:"revision"`
	Values            []VariableSnapshotEntry `json:"values"`
	HistoryNamespaces []string                `json:"history_namespaces,omitempty"`
	History           []VariableChange        `json:"history,omitempty"`
}

type VariableSnapshotEntry struct {
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
	Variable
}

// EnablePersistence restores all namespaces into an unused store. A full
// snapshot can only be installed by a principal allowed to read and write
// every namespace. The commit callback must not call back into Variables.
func (v *Variables) EnablePersistence(principal string, snapshot VariableSnapshot, commit func(VariableSnapshot) error) error {
	if len(v.namespaces) == 0 || commit == nil {
		return ErrVariablePermission
	}
	for _, grants := range v.namespaces {
		if grants[principal] != VariableReadWrite {
			return ErrVariablePermission
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.revision != 0 || v.commit != nil || len(snapshot.Values) > v.limits.MaxEntries {
		return ErrVariableRevision
	}
	now := v.now()
	historySince, err := v.validateHistory(snapshot)
	if err != nil {
		return err
	}
	store, err := NewStore(v.limits.Limits, func() time.Time { return v.currentTime })
	if err != nil {
		return err
	}
	v.currentTime = now
	seen := make(map[storeKey]struct{}, len(snapshot.Values))
	revisions := make(map[uint64]struct{}, len(snapshot.Values))
	// Keep only pointers into the already bounded snapshot while ordering
	// expiries. These were all live at the last commit, after its history.
	var expired []*VariableSnapshotEntry
	for i := range snapshot.Values {
		entry := &snapshot.Values[i]
		if v.namespaces[entry.Namespace] == nil || !variableName(entry.Key) || entry.Revision == 0 || entry.Revision > snapshot.Revision || entry.ExpiresAt.IsZero() {
			return ErrVariableRevision
		}
		name := storeKey{entry.Namespace, entry.Key}
		if _, exists := seen[name]; exists {
			return ErrVariableRevision
		}
		if _, exists := revisions[entry.Revision]; exists {
			return ErrVariableRevision
		}
		seen[name] = struct{}{}
		revisions[entry.Revision] = struct{}{}
		ttl := entry.ExpiresAt.Sub(now)
		if ttl <= 0 {
			if _, enabled := historySince[entry.Namespace]; enabled && now.Before(entry.ExpiresAt.Add(v.limits.HistoryTTL)) {
				expired = append(expired, entry)
			}
			continue
		}
		value, err := v.limits.prepare(entry.Namespace, entry.Key, entry.VariableValue, ttl)
		if err != nil {
			return err
		}
		encoded := make([]byte, variableRevisionBytes+len(value.JSON))
		binary.BigEndian.PutUint64(encoded, entry.Revision)
		copy(encoded[variableRevisionBytes:], value.JSON)
		if err := store.Set(entry.Namespace, entry.Key, encoded, ttl); err != nil {
			return err
		}
	}
	v.store = store
	v.revision = snapshot.Revision
	v.snapshotOwner = strings.Clone(principal)
	v.historySince = historySince
	// A restart starts a fresh observation epoch. Rebuild only the retained
	// suffix with new namespace-local sequences and its original absolute TTL.
	for _, change := range snapshot.History {
		if now.Before(change.At.Add(v.limits.HistoryTTL)) {
			v.record(change)
		}
	}
	slices.SortStableFunc(expired, func(a, b *VariableSnapshotEntry) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	for _, entry := range expired[max(0, len(expired)-v.limits.HistoryEntries):] {
		v.record(expiryChange(entry.Namespace, entry.Key, entry.Revision, entry.ExpiresAt))
	}
	v.commit = commit
	return nil
}

// FlushSnapshot persists the current state without creating a new revision.
// This removes stale, expired entries before a namespace is decommissioned.
func (v *Variables) FlushSnapshot(principal string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.commit == nil || v.snapshotOwner != principal {
		return ErrVariablePermission
	}
	v.advance()
	return v.commitChange(VariableChange{}, nil, v.historySince)
}

// SetHistoryPersistence takes effect at this command. Enabling must never
// copy earlier in-memory history, even when a namespace is re-enabled.
func (v *Variables) SetHistoryPersistence(principal, namespace string, enabled bool) error {
	if v.namespaces[namespace][principal] != VariableReadWrite {
		return ErrVariablePermission
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.commit == nil || v.limits.HistoryEntries == 0 {
		return ErrHistoryUnavailable
	}
	if principal != v.snapshotOwner {
		return ErrVariablePermission
	}
	_, current := v.historySince[namespace]
	if current == enabled {
		return nil
	}
	v.advance()
	scope := v.historyScope(namespace)
	next := maps.Clone(v.historySince)
	if enabled {
		if next == nil {
			next = make(map[string]uint64)
		}
		next[strings.Clone(namespace)] = scope.latest
	} else {
		delete(next, namespace)
	}
	if err := v.commitChange(VariableChange{}, nil, next); err != nil {
		return err
	}
	v.historySince = next
	scope.notify()
	return nil
}

func (v *Variables) validateHistory(snapshot VariableSnapshot) (map[string]uint64, error) {
	if len(snapshot.HistoryNamespaces) == 0 && len(snapshot.History) == 0 {
		return nil, nil
	}
	if v.limits.HistoryEntries == 0 || len(snapshot.HistoryNamespaces) > len(v.namespaces) || len(snapshot.History) > v.limits.HistoryEntries {
		return nil, ErrVariableRevision
	}
	policy := make(map[string]uint64, len(snapshot.HistoryNamespaces))
	for _, namespace := range snapshot.HistoryNamespaces {
		if _, duplicate := policy[namespace]; duplicate || v.namespaces[namespace] == nil {
			return nil, ErrVariablePermission
		}
		policy[strings.Clone(namespace)] = 0
	}
	var used int
	var lastWrite uint64
	expired := make(map[uint64]bool)
	for _, change := range snapshot.History {
		if _, enabled := policy[change.Namespace]; !enabled {
			return nil, ErrVariablePermission
		}
		if !variableName(change.Key) || change.Revision == 0 || change.Revision > snapshot.Revision || change.At.IsZero() {
			return nil, ErrVariableRevision
		}
		if change.Operation != VariableChangeExpire {
			if change.Revision <= lastWrite {
				return nil, ErrVariableRevision
			}
			lastWrite = change.Revision
		}
		switch change.Operation {
		case VariableChangeDelete:
			if change.Value != nil || change.ValueOmitted || !change.ExpiresAt.IsZero() {
				return nil, ErrVariableRevision
			}
		case VariableChangeExpire:
			if change.Value != nil || change.ValueOmitted || !change.ExpiresAt.Equal(change.At) || expired[change.Revision] {
				return nil, ErrVariableRevision
			}
			expired[change.Revision] = true
		case VariableChangeSet, VariableChangeCAS, VariableChangeIncrement,
			VariableSetAdd, VariableSetRemove, VariableQueuePush, VariableQueuePop, VariableRingPush, VariableWindowAdd:
			if change.Value == nil || !change.ExpiresAt.After(change.At) || change.ExpiresAt.Sub(change.At) > v.limits.MaxTTL {
				return nil, ErrVariableRevision
			}
			if change.Operation == VariableChangeIncrement && change.Value.Type != VariableNumber {
				return nil, ErrVariableType
			}
			if change.Operation.IsCollection() && change.Value.Type != change.Operation.collectionType() {
				return nil, ErrVariableType
			}
			if change.ValueOmitted {
				// An omitted RawMessage is encoded as null in JSON snapshots.
				switch change.Value.Type {
				case VariableString, VariableNumber, VariableBool, VariableObject, VariableArray, VariableNull:
				default:
					return nil, ErrVariableType
				}
				if len(change.Value.JSON) != 0 && string(change.Value.JSON) != "null" {
					return nil, ErrVariableJSON
				}
			} else if _, err := v.limits.prepare(change.Namespace, change.Key, *change.Value, change.ExpiresAt.Sub(change.At)); err != nil {
				return nil, err
			}
		default:
			return nil, ErrVariableRevision
		}
		if change.size() > v.limits.HistoryBytes-used {
			return nil, ErrVariableLimits
		}
		used += change.size()
	}
	for _, entry := range snapshot.Values {
		if expired[entry.Revision] {
			return nil, ErrVariableRevision
		}
	}
	return policy, nil
}

// commitChange runs under the Variables lock after advance. The Store is
// private to Variables and its clock stays at currentTime for this operation.
// A zero pending change flushes an already staged snapshot or policy update.
func (v *Variables) commitChange(pending VariableChange, value *Variable, historySince map[string]uint64) error {
	if v.commit == nil {
		return nil
	}
	snapshot := VariableSnapshot{Revision: max(v.revision, pending.Revision)}
	v.store.mu.Lock()
	entries := len(v.store.entries)
	if value != nil && v.store.entries[storeKey{pending.Namespace, pending.Key}] == nil {
		entries++
	}
	if entries > 0 {
		snapshot.Values = make([]VariableSnapshotEntry, 0, entries)
	}
	for name, entry := range v.store.entries {
		if name.namespace == pending.Namespace && name.name == pending.Key {
			continue
		}
		raw := entry.value[variableRevisionBytes:]
		snapshot.Values = append(snapshot.Values, VariableSnapshotEntry{Namespace: name.namespace, Key: name.name, Variable: Variable{
			VariableValue: VariableValue{Type: variableJSONType(raw), JSON: bytes.Clone(raw)},
			Revision:      binary.BigEndian.Uint64(entry.value), ExpiresAt: entry.expiresAt,
		}})
	}
	v.store.mu.Unlock()
	if value != nil {
		snapshot.Values = append(snapshot.Values, VariableSnapshotEntry{Namespace: pending.Namespace, Key: pending.Key, Variable: cloneVariable(*value)})
	}
	sort.Slice(snapshot.Values, func(i, j int) bool {
		left, right := snapshot.Values[i], snapshot.Values[j]
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		return left.Key < right.Key
	})
	if len(historySince) > 0 {
		snapshot.HistoryNamespaces = slices.Sorted(maps.Keys(historySince))
		first := 0
		if pending.Operation != "" {
			first = v.evictions(pending.size())
		}
		// Reserve only the opted-in suffixes. Their sequence numbers are
		// contiguous per namespace. The pending write may evict more rows.
		capacity := 0
		for namespace, after := range historySince {
			if scope := v.historyScopes[namespace]; scope != nil {
				capacity += int(scope.latest - max(scope.pruned, after))
			}
		}
		_, includePending := historySince[pending.Namespace]
		if includePending {
			capacity++
		}
		if capacity > 0 {
			snapshot.History = make([]VariableChange, 0, min(capacity, v.limits.HistoryEntries))
		}
		for i := first; i < v.historyCount; i++ {
			change := v.history[(v.historyHead+i)%len(v.history)]
			if after, enabled := historySince[change.Namespace]; enabled && change.Sequence > after {
				snapshot.History = append(snapshot.History, change.clone())
			}
		}
		if includePending {
			snapshot.History = append(snapshot.History, pending.clone())
		}
	}
	return v.commit(snapshot)
}
