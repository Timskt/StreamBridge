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

// EnablePersistence restores a snapshot into an unused store and installs a
// durable commit callback. The callback must not call back into Variables.
func (v *Variables) EnablePersistence(principal, namespace string, snapshot VariableSnapshot, commit func(VariableSnapshot) error) error {
	if v.namespaces[namespace][principal]&VariableReadWrite != VariableReadWrite || len(v.namespaces) != 1 || commit == nil {
		return ErrVariablePermission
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
	seen := make(map[string]struct{}, len(snapshot.Values))
	for _, entry := range snapshot.Values {
		if entry.Namespace != namespace || !variableName(entry.Key) || entry.Revision == 0 || entry.Revision > snapshot.Revision || entry.ExpiresAt.IsZero() {
			return ErrVariableRevision
		}
		if _, exists := seen[entry.Key]; exists {
			return ErrVariableRevision
		}
		seen[entry.Key] = struct{}{}
		ttl := entry.ExpiresAt.Sub(now)
		if ttl <= 0 {
			continue
		}
		value, err := v.prepare(namespace, entry.Key, entry.VariableValue, ttl)
		if err != nil {
			return err
		}
		encoded := make([]byte, variableRevisionBytes+len(value.JSON))
		binary.BigEndian.PutUint64(encoded, entry.Revision)
		copy(encoded[variableRevisionBytes:], value.JSON)
		if err := store.Set(namespace, entry.Key, encoded, ttl); err != nil {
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
	sort.Slice(snapshot.Values, func(i, j int) bool { return snapshot.Values[i].Key < snapshot.Values[j].Key })
	return v.commit(snapshot)
}
