package automation

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrVariableLimits     = errors.New("variable limits or history limits are invalid")
	ErrVariablePolicy     = errors.New("variable namespace permissions are invalid or exceed limits")
	ErrVariablePermission = errors.New("variable namespace permission denied")
	ErrVariableTTL        = errors.New("variable TTL must be positive and within the configured maximum")
	ErrVariableJSON       = errors.New("variable value must be valid UTF-8 JSON")
	ErrVariableType       = errors.New("variable JSON type does not match its declared or existing type")
	ErrVariableInteger    = errors.New("variable increment requires a signed 64-bit JSON integer")
	ErrVariableOverflow   = errors.New("variable increment exceeds the signed 64-bit integer range")
	ErrVariableRevision   = errors.New("variable revision counter exhausted")
	ErrHistoryUnavailable = errors.New("variable history requires a persistent variable store and bounded history")
)

type VariableType string

const (
	VariableString VariableType = "string"
	VariableNumber VariableType = "number"
	VariableBool   VariableType = "bool"
	VariableObject VariableType = "object"
	VariableArray  VariableType = "array"
	VariableNull   VariableType = "null"
)

type VariablePermission uint8

const (
	VariableRead VariablePermission = 1 << iota
	VariableWrite
	VariableReadWrite = VariableRead | VariableWrite
)

// VariableValue requires an explicit type and one complete JSON value. JSON is
// compacted on write. The type stays fixed until the variable expires or is
// deleted. Numbers retain their JSON precision, including integers above 2^53.
type VariableValue struct {
	Type VariableType    `json:"type"`
	JSON json.RawMessage `json:"value"`
}

type Variable struct {
	VariableValue
	Revision  uint64    `json:"revision"`
	ExpiresAt time.Time `json:"expires_at"`
}

// VariableLimits bounds configured namespace grants, live values and optional
// recent history. Live byte limits include namespace, key, compacted JSON and an
// eight-byte revision. Names and principal IDs have a 128-byte maximum. History
// byte counts include namespace, key and JSON. HistoryEntries bounds its fixed
// metadata. Enable history with all three History fields, using at least 256
// HistoryBytes. Leave all three at zero to retain no history.
type VariableLimits struct {
	Limits
	MaxNamespaces  int
	MaxGrants      int
	MaxTTL         time.Duration
	HistoryEntries int
	HistoryBytes   int
	HistoryTTL     time.Duration
}

type VariableOperation string

const (
	VariableChangeSet       VariableOperation = "set"
	VariableChangeCAS       VariableOperation = "compare_and_swap"
	VariableChangeIncrement VariableOperation = "increment"
	VariableChangeDelete    VariableOperation = "delete"
	VariableChangeExpire    VariableOperation = "expire"
)

// VariableChange records successful writes, deletes and expiry. Deletes and
// expiry have no value.
// Oversized values retain their type with ValueOmitted set. History expires
// independently of live values, so enabling it can retain a deleted value until
// HistoryTTL or capacity eviction. Sequence is independent of the durable value
// revision and is scoped to a namespace and a store instance.
type VariableChange struct {
	Sequence     uint64            `json:"-"`
	Revision     uint64            `json:"revision"`
	Namespace    string            `json:"namespace"`
	Key          string            `json:"key"`
	Operation    VariableOperation `json:"operation"`
	At           time.Time         `json:"at"`
	Value        *VariableValue    `json:"value,omitempty"`
	ExpiresAt    time.Time         `json:"expires_at,omitempty,omitzero"`
	ValueOmitted bool              `json:"value_omitted,omitempty"`
}

// Variables adds typed values, exact-namespace grants, atomic updates and bounded
// history to an exclusively owned Store. Construct it with NewVariables. The
// caller authenticates principal IDs before using this API. Namespace grants
// are immutable. Operations start no goroutines, timers or callbacks and lazily
// reclaim expired values and history. Returned values own their JSON bytes.
type Variables struct {
	mu            sync.Mutex
	store         *Store
	limits        VariableLimits
	namespaces    map[string]map[string]VariablePermission
	now           func() time.Time
	currentTime   time.Time
	revision      uint64
	history       []VariableChange
	historyHead   int
	historyCount  int
	historyBytes  int
	historyScopes map[string]*variableHistoryScope
	historySince  map[string]uint64 // per-namespace sequence at opt-in, exclusive
	snapshotOwner string
	commit        func(VariableSnapshot) error
}

const variableNameBytes = 128
const variableRevisionBytes = 8

// NewVariables copies the supplied policies. Each namespace maps authenticated
// principal IDs to permissions. There are no wildcard or inherited grants.
// An injected clock must be non-decreasing and must not call back into Variables.
func NewVariables(limits VariableLimits, namespaces map[string]map[string]VariablePermission, now func() time.Time) (*Variables, error) {
	if limits.MaxNamespaces <= 0 || limits.MaxGrants <= 0 || limits.MaxTTL <= 0 {
		return nil, ErrVariableLimits
	}
	historyDisabled := limits.HistoryEntries == 0 && limits.HistoryBytes == 0 && limits.HistoryTTL == 0
	if !historyDisabled && (limits.HistoryEntries <= 0 || limits.HistoryBytes < 2*variableNameBytes || limits.HistoryTTL <= 0) {
		return nil, ErrVariableLimits
	}
	if len(namespaces) > limits.MaxNamespaces {
		return nil, ErrVariablePolicy
	}
	if now == nil {
		now = time.Now
	}
	v := &Variables{limits: limits, namespaces: make(map[string]map[string]VariablePermission), now: now}
	grants := 0
	for namespace, principals := range namespaces {
		if !variableName(namespace) {
			return nil, ErrVariablePolicy
		}
		if len(principals) > limits.MaxGrants-grants {
			return nil, ErrVariablePolicy
		}
		grants += len(principals)
		owned := make(map[string]VariablePermission, len(principals))
		for principal, permission := range principals {
			if !variableName(principal) || permission == 0 || permission&^VariableReadWrite != 0 {
				return nil, ErrVariablePolicy
			}
			owned[strings.Clone(principal)] = permission
		}
		v.namespaces[strings.Clone(namespace)] = owned
	}
	store, err := NewStore(limits.Limits, func() time.Time { return v.currentTime })
	if err != nil {
		return nil, err
	}
	v.store = store
	return v, nil
}

func (v *Variables) Get(principal, namespace, key string) (Variable, bool, error) {
	if err := v.authorize(principal, namespace, key, VariableRead); err != nil {
		return Variable{}, false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	value, ok := v.read(namespace, key)
	return cloneVariable(value), ok, nil
}

// ValidateSet checks the same immutable policy, value, type, TTL and per-entry
// constraints as Set without changing live values, revisions, history or
// expiry state. Capacity against other concurrent writes remains an execution
// time check.
func (v *Variables) ValidateSet(principal, namespace, key string, value VariableValue, ttl time.Duration) error {
	if err := v.authorize(principal, namespace, key, VariableWrite); err != nil {
		return err
	}
	_, err := v.limits.prepare(namespace, key, value, ttl)
	return err
}

// Set atomically replaces a value and its TTL. A failed write preserves its
// existing value, expiry, revision and history.
func (v *Variables) Set(principal, namespace, key string, value VariableValue, ttl time.Duration) (Variable, error) {
	if err := v.authorize(principal, namespace, key, VariableWrite); err != nil {
		return Variable{}, err
	}
	prepared, err := v.limits.prepare(namespace, key, value, ttl)
	if err != nil {
		return Variable{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	return v.write(namespace, key, prepared, ttl, VariableChangeSet)
}

// CompareAndSwap writes only if the live revision matches expected. An expected
// revision of zero creates an absent value. Revisions never repeat, including
// across expiry and deletion, for this Variables instance. A mismatch returns
// an empty value and false. Comparing requires both read and write permission.
func (v *Variables) CompareAndSwap(principal, namespace, key string, expected uint64, value VariableValue, ttl time.Duration) (Variable, bool, error) {
	if err := v.authorize(principal, namespace, key, VariableReadWrite); err != nil {
		return Variable{}, false, err
	}
	prepared, err := v.limits.prepare(namespace, key, value, ttl)
	if err != nil {
		return Variable{}, false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	current, _ := v.read(namespace, key)
	if current.Revision != expected {
		return Variable{}, false, nil
	}
	written, err := v.write(namespace, key, prepared, ttl, VariableChangeCAS)
	return written, err == nil, err
}

// Increment atomically adds delta and refreshes the TTL. Missing values start
// at zero. Existing numbers must use a signed 64-bit integer representation.
// Fractional, exponent and out-of-range JSON numbers fail without modification.
func (v *Variables) Increment(principal, namespace, key string, delta int64, ttl time.Duration) (Variable, error) {
	if err := v.authorize(principal, namespace, key, VariableReadWrite); err != nil {
		return Variable{}, err
	}
	if ttl <= 0 || ttl > v.limits.MaxTTL {
		return Variable{}, ErrVariableTTL
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	current, exists := v.read(namespace, key)
	var number int64
	if exists {
		if current.Type != VariableNumber {
			return Variable{}, ErrVariableType
		}
		parsed, err := strconv.ParseInt(string(current.JSON), 10, 64)
		if err != nil {
			return Variable{}, ErrVariableInteger
		}
		number = parsed
	}
	if delta > 0 && number > math.MaxInt64-delta || delta < 0 && number < math.MinInt64-delta {
		return Variable{}, ErrVariableOverflow
	}
	value := VariableValue{Type: VariableNumber, JSON: json.RawMessage(strconv.FormatInt(number+delta, 10))}
	return v.write(namespace, key, value, ttl, VariableChangeIncrement)
}

func (v *Variables) Delete(principal, namespace, key string) (bool, error) {
	if err := v.authorize(principal, namespace, key, VariableWrite); err != nil {
		return false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	if _, exists := v.read(namespace, key); !exists {
		return false, nil
	}
	if v.revision == math.MaxUint64 {
		return false, ErrVariableRevision
	}
	change := v.change(namespace, key, Variable{Revision: v.revision + 1}, VariableChangeDelete)
	if err := v.commitChange(change, nil, v.historySince); err != nil {
		return false, err
	}
	v.store.Delete(namespace, key)
	v.revision++
	v.record(change)
	return true, nil
}

// History returns retained changes for one authorized namespace in revision
// order, excluding revisions at or below after. Capacity and TTL eviction can
// leave gaps. It returns independent copies and keeps no subscription state.
func (v *Variables) History(principal, namespace string, after uint64) ([]VariableChange, error) {
	if !variableName(principal) || !variableName(namespace) || v.namespaces[namespace][principal]&VariableRead == 0 {
		return nil, ErrVariablePermission
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.advance()
	return v.readHistory(namespace, after, false), nil
}

func (v *Variables) authorize(principal, namespace, key string, permission VariablePermission) error {
	if !variableName(principal) || !variableName(namespace) || v.namespaces[namespace][principal]&permission != permission {
		return ErrVariablePermission
	}
	if !variableName(key) {
		return ErrInvalidKey
	}
	return nil
}

// ValidateValue checks the shape and byte budget of a draft value. A caller
// validating a draft against a different policy must check its own grants.
func (l VariableLimits) ValidateValue(namespace, key string, value VariableValue, ttl time.Duration) error {
	if !variableName(namespace) || !variableName(key) {
		return ErrInvalidKey
	}
	_, err := l.prepare(namespace, key, value, ttl)
	return err
}

func (l VariableLimits) prepare(namespace, key string, value VariableValue, ttl time.Duration) (VariableValue, error) {
	if ttl <= 0 || ttl > l.MaxTTL {
		return VariableValue{}, ErrVariableTTL
	}
	limit := l.MaxEntryBytes - variableRevisionBytes
	if len(value.JSON) > limit || !(storeKey{namespace, key}).fits(limit-len(value.JSON)) {
		return VariableValue{}, ErrEntryTooLarge
	}
	if !utf8.Valid(value.JSON) || !json.Valid(value.JSON) {
		return VariableValue{}, ErrVariableJSON
	}
	var compact bytes.Buffer
	compact.Grow(len(value.JSON))
	if err := json.Compact(&compact, value.JSON); err != nil {
		return VariableValue{}, ErrVariableJSON
	}
	value.JSON = compact.Bytes()
	if variableJSONType(value.JSON) != value.Type {
		return VariableValue{}, ErrVariableType
	}
	return value, nil
}

// The Variables mutex guards every access to its private Store. Its clock reads
// only currentTime, giving the whole operation one expiry boundary.
func (v *Variables) advance() {
	v.currentTime = v.now()
	for v.historyCount > 0 && !v.currentTime.Before(v.history[v.historyHead].At.Add(v.limits.HistoryTTL)) {
		v.dropHistory()
	}
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	for len(v.store.expiring) > 0 && !v.currentTime.Before(v.store.expiring[0].expiresAt) {
		entry := v.store.expiring[0]
		v.store.remove(entry)
		if v.limits.HistoryEntries > 0 && v.currentTime.Before(entry.expiresAt.Add(v.limits.HistoryTTL)) {
			v.record(expiryChange(entry.key.namespace, entry.key.name, binary.BigEndian.Uint64(entry.value), entry.expiresAt))
		}
	}
}

// Lazy expiry and recovery after downtime have the same absolute deadline.
func expiryChange(namespace, key string, revision uint64, at time.Time) VariableChange {
	return VariableChange{Namespace: namespace, Key: key, Revision: revision, Operation: VariableChangeExpire, At: at, ExpiresAt: at}
}

// read returns internally immutable JSON. Public operations copy it before
// returning, and history makes its own bounded copy.
func (v *Variables) read(namespace, key string) (Variable, bool) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	entry := v.store.entries[storeKey{namespace, key}]
	if entry == nil {
		return Variable{}, false
	}
	value := entry.value[variableRevisionBytes:]
	return Variable{
		VariableValue: VariableValue{Type: variableJSONType(value), JSON: value},
		Revision:      binary.BigEndian.Uint64(entry.value),
		ExpiresAt:     entry.expiresAt,
	}, true
}

func (v *Variables) write(namespace, key string, value VariableValue, ttl time.Duration, operation VariableOperation) (Variable, error) {
	current, exists := v.read(namespace, key)
	if exists && current.Type != value.Type {
		return Variable{}, ErrVariableType
	}
	if v.revision == math.MaxUint64 {
		return Variable{}, ErrVariableRevision
	}
	encoded := make([]byte, variableRevisionBytes+len(value.JSON))
	binary.BigEndian.PutUint64(encoded, v.revision+1)
	copy(encoded[variableRevisionBytes:], value.JSON)
	pending := Variable{VariableValue: value, Revision: v.revision + 1, ExpiresAt: v.currentTime.Add(ttl)}
	change := v.change(namespace, key, pending, operation)
	if v.commit != nil {
		// Validate the write against actual Store quotas before touching disk.
		// No other code can alter this private Store until the mutation finishes.
		name := storeKey{namespace, key}
		v.store.mu.Lock()
		_, _, err := v.store.admission(name, encoded)
		v.store.mu.Unlock()
		if err != nil {
			return Variable{}, err
		}
		if err := v.commitChange(change, &pending, v.historySince); err != nil {
			return Variable{}, err
		}
	}
	if err := v.store.Set(namespace, key, encoded, ttl); err != nil {
		return Variable{}, err
	}
	v.revision++
	v.record(change)
	return pending, nil
}

func (v *Variables) change(namespace, key string, value Variable, operation VariableOperation) VariableChange {
	change := VariableChange{Revision: value.Revision, Namespace: namespace, Key: key, Operation: operation, At: v.currentTime, ExpiresAt: value.ExpiresAt}
	if v.limits.HistoryEntries > 0 && operation != VariableChangeDelete && operation != VariableChangeExpire {
		historical := VariableValue{Type: value.Type}
		if len(value.JSON) <= v.limits.HistoryBytes-len(namespace)-len(key) {
			historical.JSON = value.JSON
		} else {
			change.ValueOmitted = true
		}
		change.Value = &historical
	}
	return change
}

func (change VariableChange) size() int {
	size := len(change.Namespace) + len(change.Key)
	if change.Value != nil && !change.ValueOmitted {
		size += len(change.Value.JSON)
	}
	return size
}

func (change VariableChange) clone() VariableChange {
	if change.Value != nil {
		value := *change.Value
		if change.ValueOmitted {
			value.JSON = nil
		} else {
			value.JSON = bytes.Clone(value.JSON)
		}
		change.Value = &value
	}
	return change
}

// A pending disk commit and the in-memory ring must evict exactly the same
// prefix, including when an unarchived namespace consumes shared capacity.
func (v *Variables) evictions(size int) int {
	remaining := v.historyBytes
	for i := range v.historyCount {
		if v.historyCount-i < v.limits.HistoryEntries && size <= v.limits.HistoryBytes-remaining {
			return i
		}
		remaining -= v.history[(v.historyHead+i)%len(v.history)].size()
	}
	return v.historyCount
}

func (v *Variables) record(change VariableChange) {
	if v.limits.HistoryEntries == 0 {
		return
	}
	scope := v.historyScope(change.Namespace)
	scope.latest++
	scope.notify()
	change.Sequence = scope.latest
	size := change.size()
	for range v.evictions(size) {
		v.dropHistory()
	}
	if v.history == nil {
		v.history = make([]VariableChange, v.limits.HistoryEntries)
	}
	index := (v.historyHead + v.historyCount) % len(v.history)
	change.Namespace = strings.Clone(change.Namespace)
	change.Key = strings.Clone(change.Key)
	v.history[index] = change.clone()
	v.historyCount++
	v.historyBytes += size
}

func (v *Variables) dropHistory() {
	change := v.history[v.historyHead]
	scope := v.historyScopes[change.Namespace]
	scope.pruned = change.Sequence
	scope.notify()
	v.historyBytes -= change.size()
	v.history[v.historyHead] = VariableChange{}
	v.historyHead = (v.historyHead + 1) % len(v.history)
	v.historyCount--
}

func cloneVariable(value Variable) Variable {
	value.JSON = bytes.Clone(value.JSON)
	return value
}

func variableName(name string) bool {
	return name != "" && len(name) <= variableNameBytes && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) == -1
}

func variableJSONType(value []byte) VariableType {
	switch value[0] {
	case '"':
		return VariableString
	case '{':
		return VariableObject
	case '[':
		return VariableArray
	case 't', 'f':
		return VariableBool
	case 'n':
		return VariableNull
	default:
		return VariableNumber
	}
}
