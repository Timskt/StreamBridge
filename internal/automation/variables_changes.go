package automation

import (
	"bytes"
	"crypto/rand"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// VariableScope reports the keys and bytes the principal can browse. Limits are
// shared by all namespaces. Usage excludes namespaces without a read grant.
type VariableScope struct {
	Namespace string             `json:"namespace"`
	Access    VariablePermission `json:"access"`
	Entries   int                `json:"entries"`
	Bytes     int                `json:"bytes"`
}

func (v *Variables) Scopes(principal string) ([]VariableScope, VariableLimits) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	var scopes []VariableScope
	indices := make(map[string]int, len(v.namespaces))
	for namespace, grants := range v.namespaces {
		if access := grants[principal]; access != 0 {
			indices[namespace] = len(scopes)
			scopes = append(scopes, VariableScope{Namespace: namespace, Access: access})
		}
	}
	v.store.mu.Lock()
	for key, entry := range v.store.entries {
		if index, allowed := indices[key.namespace]; allowed && scopes[index].Access&VariableRead != 0 {
			scopes[index].Entries++
			scopes[index].Bytes += entry.size()
		}
	}
	v.store.mu.Unlock()
	sort.Slice(scopes, func(i, j int) bool { return scopes[i].Namespace < scopes[j].Namespace })
	return scopes, v.limits
}

// VariableKey lists live metadata and an optional, bounded value preview.
type VariableKey struct {
	Key       string       `json:"key"`
	Type      VariableType `json:"type"`
	ExpiresAt time.Time    `json:"expires_at"`
	Preview   string       `json:"preview,omitempty"`
}

func (v *Variables) Keys(principal, namespace, prefix string) ([]VariableKey, error) {
	return v.variableKeys(principal, namespace, prefix, false)
}

// KeysWithPreview includes up to 96 bytes of JSON text per variable.
func (v *Variables) KeysWithPreview(principal, namespace, prefix string) ([]VariableKey, error) {
	return v.variableKeys(principal, namespace, prefix, true)
}

func (v *Variables) variableKeys(principal, namespace, prefix string, preview bool) ([]VariableKey, error) {
	if v.namespaces[namespace][principal]&VariableRead == 0 {
		return nil, ErrVariablePermission
	}
	if prefix != "" && !variableName(prefix) {
		return nil, ErrInvalidKey
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	keys := make([]VariableKey, 0)
	v.store.mu.Lock()
	for name, entry := range v.store.entries {
		if name.namespace == namespace && strings.HasPrefix(name.name, prefix) {
			value := entry.value[variableRevisionBytes:]
			key := VariableKey{Key: name.name, Type: variableJSONType(value), ExpiresAt: entry.expiresAt}
			if preview {
				key.Preview = variablePreview(value)
			}
			keys = append(keys, key)
		}
	}
	v.store.mu.Unlock()
	sort.Slice(keys, func(i, j int) bool { return keys[i].Key < keys[j].Key })
	return keys, nil
}

func variablePreview(value []byte) string {
	const maxBytes = 96
	if len(value) <= maxBytes {
		return string(value)
	}
	end := maxBytes - len("…")
	for !utf8.RuneStart(value[end]) {
		end--
	}
	return string(value[:end]) + "…"
}

type variableHistoryScope struct {
	latest uint64
	pruned uint64
	wake   chan struct{}
}

func (v *Variables) historyScope(namespace string) *variableHistoryScope {
	if v.historyScopes == nil {
		v.historyScopes = make(map[string]*variableHistoryScope)
	}
	scope := v.historyScopes[namespace]
	if scope == nil {
		scope = new(variableHistoryScope)
		v.historyScopes[strings.Clone(namespace)] = scope
	}
	return scope
}

// VariableHistoryPage pairs a bounded history read with a namespace wake
// signal. There is one channel per observed namespace, with no retained
// subscriber state. Epoch identifies this in-memory history across reconnects.
type VariableHistoryPage struct {
	Changes []VariableChange
	Epoch   string
	Latest  uint64
	Gap     bool
	Wake    <-chan struct{}
	Expiry  time.Duration
}

func (v *Variables) ObserveHistory(principal, namespace string, after uint64, epoch string, wait bool) (VariableHistoryPage, error) {
	if v.namespaces[namespace][principal]&VariableRead == 0 {
		return VariableHistoryPage{}, ErrVariablePermission
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	if v.historyEpoch == "" {
		v.historyEpoch = rand.Text()
	}
	scope := v.historyScope(namespace)
	reset := epoch != "" && epoch != v.historyEpoch || after > scope.latest
	page := VariableHistoryPage{Epoch: v.historyEpoch, Latest: scope.latest, Gap: reset || after < scope.pruned}
	if reset {
		after = 0
	}
	page.Changes = v.readHistory(namespace, after, true)
	if wait && len(page.Changes) == 0 && !page.Gap && v.limits.HistoryEntries > 0 {
		if scope.wake == nil {
			scope.wake = make(chan struct{})
		}
		page.Wake = scope.wake
		// Schedule against the next expiry in this namespace only. Accesses
		// to the private store are serialized by v.mu.
		for _, entry := range v.store.expiring {
			if entry.key.namespace == namespace {
				due := entry.expiresAt.Sub(v.currentTime)
				if page.Expiry == 0 || due < page.Expiry {
					page.Expiry = due
				}
			}
		}
	}
	return page, nil
}

func (v *Variables) readHistory(namespace string, after uint64, observations bool) []VariableChange {
	var changes []VariableChange
	for i := range v.historyCount {
		change := v.history[(v.historyHead+i)%len(v.history)]
		if change.Namespace != namespace {
			continue
		}
		if observations && change.Sequence <= after || !observations && (change.Revision <= after || change.Operation == VariableChangeExpire) {
			continue
		}
		if change.Value != nil {
			value := *change.Value
			value.JSON = bytes.Clone(value.JSON)
			change.Value = &value
		}
		changes = append(changes, change)
	}
	return changes
}
