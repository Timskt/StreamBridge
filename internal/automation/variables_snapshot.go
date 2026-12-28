package automation

import (
	"bytes"
	"encoding/binary"
	"sort"
	"time"
)

// VariableSnapshot carries the live state and revision watermark. History
// stays in memory, so deleted and expired values are excluded from new saves.
type VariableSnapshot struct {
	Revision uint64                  `json:"revision"`
	Values   []VariableSnapshotEntry `json:"values"`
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
	store, err := NewStore(v.limits.Limits, func() time.Time { return v.currentTime })
	if err != nil {
		return err
	}
	v.currentTime = now
	seen := make(map[storeKey]struct{}, len(snapshot.Values))
	revisions := make(map[uint64]struct{}, len(snapshot.Values))
	for _, entry := range snapshot.Values {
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
			continue
		}
		value, err := v.prepare(entry.Namespace, entry.Key, entry.VariableValue, ttl)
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
	v.commit = commit
	return nil
}

// commitChange runs under the Variables lock after advance. The Store is
// private to Variables and its clock stays at currentTime for this operation.
func (v *Variables) commitChange(namespace, key string, value *Variable) error {
	if v.commit == nil {
		return nil
	}
	snapshot := VariableSnapshot{Revision: v.revision + 1}
	v.store.mu.Lock()
	for name, entry := range v.store.entries {
		if name.namespace == namespace && name.name == key {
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
		snapshot.Values = append(snapshot.Values, VariableSnapshotEntry{Namespace: namespace, Key: key, Variable: cloneVariable(*value)})
	}
	sort.Slice(snapshot.Values, func(i, j int) bool {
		left, right := snapshot.Values[i], snapshot.Values[j]
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		return left.Key < right.Key
	})
	return v.commit(snapshot)
}
