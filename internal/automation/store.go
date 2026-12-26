package automation

import (
	"bytes"
	"container/heap"
	"errors"
	"strings"
	"sync"
	"time"
)

var (
	ErrInvalidLimits = errors.New("context store limits must be positive")
	ErrInvalidKey    = errors.New("context namespace and key must be non-empty")
	ErrInvalidTTL    = errors.New("context TTL must be positive")
	ErrEntryTooLarge = errors.New("context entry exceeds the per-entry byte limit")
	ErrEntryLimit    = errors.New("context store entry count limit reached")
	ErrByteLimit     = errors.New("context store total byte limit reached")
)

// Limits apply across all namespaces. Byte counts include the namespace, key
// and value of each entry.
type Limits struct {
	MaxEntries    int
	MaxEntryBytes int
	MaxBytes      int
}

// Store holds temporary values in memory and is safe for concurrent use.
// Construct it with NewStore. Operations reclaim expired entries lazily.
type Store struct {
	mu       sync.Mutex
	limits   Limits
	now      func() time.Time
	entries  map[storeKey]*storeEntry
	expiring expirationQueue
	bytes    int
}

// NewStore uses time.Now if now is nil. An injected clock must be
// non-decreasing and must not call back into the store.
func NewStore(limits Limits, now func() time.Time) (*Store, error) {
	if limits.MaxEntries <= 0 || limits.MaxEntryBytes <= 0 || limits.MaxBytes <= 0 {
		return nil, ErrInvalidLimits
	}
	if now == nil {
		now = time.Now
	}
	return &Store{limits: limits, now: now, entries: make(map[storeKey]*storeEntry)}, nil
}

// Set copies value and starts its TTL. Updating an entry replaces its value and
// expiry together. A quota error leaves any existing live value intact.
func (s *Store) Set(namespace, key string, value []byte, ttl time.Duration) error {
	if namespace == "" || key == "" {
		return ErrInvalidKey
	}
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	k := storeKey{namespace, key}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.expire(now)
	entry, usedBytes, err := s.admission(k, value)
	if err != nil {
		return err
	}
	size := len(namespace) + len(key) + len(value)

	if entry == nil {
		// Own the strings as well as the value. A short substring may hold a
		// reference to a much larger input buffer.
		k = storeKey{strings.Clone(namespace), strings.Clone(key)}
		entry = &storeEntry{key: k, value: bytes.Clone(value), expiresAt: now.Add(ttl)}
		s.entries[k] = entry
		heap.Push(&s.expiring, entry)
	} else {
		entry.value = bytes.Clone(value)
		entry.expiresAt = now.Add(ttl)
		heap.Fix(&s.expiring, entry.index)
	}
	s.bytes = usedBytes + size
	return nil
}

// admission checks quotas with expired entries already reclaimed and mu held.
func (s *Store) admission(k storeKey, value []byte) (*storeEntry, int, error) {
	if len(value) > s.limits.MaxEntryBytes || !k.fits(s.limits.MaxEntryBytes-len(value)) {
		return nil, 0, ErrEntryTooLarge
	}
	entry := s.entries[k]
	usedBytes := s.bytes
	if entry == nil {
		if len(s.entries) >= s.limits.MaxEntries {
			return nil, 0, ErrEntryLimit
		}
	} else {
		usedBytes -= entry.size()
	}
	if len(k.namespace)+len(k.name)+len(value) > s.limits.MaxBytes-usedBytes {
		return nil, 0, ErrByteLimit
	}
	return entry, usedBytes, nil
}

// Get returns an independent copy of the value if its TTL has not elapsed.
func (s *Store) Get(namespace, key string) ([]byte, bool) {
	k := storeKey{namespace, key}
	if !k.fits(min(s.limits.MaxEntryBytes, s.limits.MaxBytes)) {
		return nil, false
	}
	s.mu.Lock()
	s.expire(s.now())
	entry := s.entries[k]
	if entry == nil {
		s.mu.Unlock()
		return nil, false
	}
	value := entry.value
	s.mu.Unlock()
	return bytes.Clone(value), true
}

// Delete reports whether a live entry existed.
func (s *Store) Delete(namespace, key string) bool {
	k := storeKey{namespace, key}
	if !k.fits(min(s.limits.MaxEntryBytes, s.limits.MaxBytes)) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(s.now())
	entry := s.entries[k]
	if entry == nil {
		return false
	}
	s.remove(entry)
	return true
}

func (s *Store) expire(now time.Time) {
	for len(s.expiring) > 0 && !now.Before(s.expiring[0].expiresAt) {
		s.remove(s.expiring[0])
	}
}

func (s *Store) remove(entry *storeEntry) {
	heap.Remove(&s.expiring, entry.index)
	delete(s.entries, entry.key)
	s.bytes -= entry.size()
}

type storeKey struct {
	namespace string
	name      string
}

func (k storeKey) fits(limit int) bool {
	return len(k.namespace) <= limit && len(k.name) <= limit-len(k.namespace)
}

type storeEntry struct {
	key       storeKey
	value     []byte
	expiresAt time.Time
	index     int
}

func (e *storeEntry) size() int {
	return len(e.key.namespace) + len(e.key.name) + len(e.value)
}

// Keep one heap element per live entry so TTL refreshes also have bounded cost.
type expirationQueue []*storeEntry

func (q expirationQueue) Len() int           { return len(q) }
func (q expirationQueue) Less(i, j int) bool { return q[i].expiresAt.Before(q[j].expiresAt) }

func (q expirationQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}

func (q *expirationQueue) Push(value any) {
	entry := value.(*storeEntry)
	entry.index = len(*q)
	*q = append(*q, entry)
}

func (q *expirationQueue) Pop() any {
	last := len(*q) - 1
	entry := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	return entry
}
