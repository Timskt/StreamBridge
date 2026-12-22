package automation

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T, limits Limits, now func() time.Time) *Store {
	t.Helper()
	store, err := NewStore(limits, now)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestStoreIsolatesNamespacesAndCopiesValues(t *testing.T) {
	s := newTestStore(t, Limits{MaxEntries: 3, MaxEntryBytes: 16, MaxBytes: 48}, nil)
	value := []byte("on")
	if err := s.Set("a/b", "c", value, time.Minute); err != nil {
		t.Fatal(err)
	}
	value[0] = 'x'
	if err := s.Set("a", "b/c", []byte("off"), time.Minute); err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get("a/b", "c")
	if !ok || string(got) != "on" {
		t.Fatalf("Get(a/b, c) = %q, %v", got, ok)
	}
	got[0] = 'x'
	if got, _ := s.Get("a/b", "c"); string(got) != "on" {
		t.Fatalf("Get exposed stored bytes: %q", got)
	}
	if !s.Delete("a/b", "c") || s.Delete("a/b", "c") {
		t.Fatal("Delete must report whether the entry existed")
	}
	if got, ok := s.Get("a", "b/c"); !ok || string(got) != "off" {
		t.Fatalf("other namespace affected by delete: %q, %v", got, ok)
	}
	if err := s.Set("a", "empty", nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Get("a", "empty"); !ok || got != nil {
		t.Fatalf("empty entry = %q, %v", got, ok)
	}
}

func TestStoreExpiryAndRenewal(t *testing.T) {
	now := time.Unix(0, 0)
	s := newTestStore(t, Limits{MaxEntries: 2, MaxEntryBytes: 6, MaxBytes: 12}, func() time.Time { return now })
	if err := s.Set("a", "x", []byte("old"), time.Second); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if err := s.Set("a", "x", []byte("new"), 2*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.expiring) != 1 {
		t.Fatalf("renewal grew expiry queue to %d entries", len(s.expiring))
	}
	if err := s.Set("b", "x", []byte("gone"), time.Second); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Second)
	// Setting an unrelated key must recover both count and byte quotas.
	if err := s.Set("c", "x", []byte("same"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if s.Delete("b", "x") {
		t.Fatal("expired entry remained visible to Delete")
	}
	if got, ok := s.Get("a", "x"); !ok || string(got) != "new" {
		t.Fatalf("renewed entry took original expiry: %q, %v", got, ok)
	}
	if err := s.Set("c", "x", nil, time.Second); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Second)
	if _, ok := s.Get("a", "x"); ok {
		t.Fatal("entry remained visible at its expiry")
	}
	if len(s.entries) != 0 || len(s.expiring) != 0 || s.bytes != 0 {
		t.Fatal("Get did not reclaim all entries with elapsed TTL, including shortened renewal")
	}
	if err := s.Set("c", "x", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if s.Delete("c", "x") || s.bytes != 0 {
		t.Fatal("Delete did not reclaim the expired entry")
	}
}

func TestStoreQuotasAndFailedReplacement(t *testing.T) {
	now := time.Unix(0, 0)
	s := newTestStore(t, Limits{MaxEntries: 2, MaxEntryBytes: 7, MaxBytes: 8}, func() time.Time { return now })
	if err := s.Set("a", "x", []byte("123"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("b", "x", []byte("1"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("c", "z", nil, time.Minute); err != ErrEntryLimit {
		t.Fatalf("count limit returned %v", err)
	}
	if err := s.Set("a", "x", []byte("1234"), time.Nanosecond); err != ErrByteLimit {
		t.Fatalf("total byte limit returned %v", err)
	}
	now = now.Add(time.Nanosecond)
	if got, ok := s.Get("a", "x"); !ok || string(got) != "123" {
		t.Fatalf("failed replacement changed the entry: %q, %v", got, ok)
	}
	if err := s.Set("a", "x", []byte("123456"), time.Minute); err != ErrEntryTooLarge {
		t.Fatalf("per-entry limit returned %v", err)
	}
	if !s.Delete("b", "x") {
		t.Fatal("Delete failed")
	}
	if err := s.Set("a", "x", []byte("12345"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("c", "z", nil, time.Minute); err != ErrByteLimit {
		t.Fatalf("insert over the total byte limit returned %v", err)
	}
	if err := s.Set("a", "x", []byte("1234"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("c", "z", nil, time.Minute); err != nil {
		t.Fatalf("smaller replacement did not release quota: %v", err)
	}
}

func TestStoreValidatesLimitsKeysAndTTL(t *testing.T) {
	for _, limits := range []Limits{
		{MaxEntryBytes: 16, MaxBytes: 32},
		{MaxEntries: 2, MaxBytes: 32},
		{MaxEntries: 2, MaxEntryBytes: 16, MaxBytes: -1},
	} {
		if _, err := NewStore(limits, nil); err != ErrInvalidLimits {
			t.Fatalf("NewStore(%+v) = %v", limits, err)
		}
	}
	s := newTestStore(t, Limits{MaxEntries: 2, MaxEntryBytes: 3, MaxBytes: 6}, nil)
	for _, test := range []struct {
		namespace, key string
		ttl            time.Duration
		want           error
	}{
		{"", "x", time.Second, ErrInvalidKey},
		{"a", "", time.Second, ErrInvalidKey},
		{"a", "x", 0, ErrInvalidTTL},
		{"a", "x", -time.Second, ErrInvalidTTL},
		{"中", "x", time.Second, ErrEntryTooLarge},
		{"a", "long", time.Second, ErrEntryTooLarge},
	} {
		if err := s.Set(test.namespace, test.key, nil, test.ttl); err != test.want {
			t.Fatalf("Set(%q, %q, nil, %s) = %v, want %v", test.namespace, test.key, test.ttl, err, test.want)
		}
	}
	if _, ok := s.Get("a", "long"); ok || s.Delete("a", "long") {
		t.Fatal("oversized key appeared in the store")
	}
}

func TestStoreConcurrentUse(t *testing.T) {
	const workers = 8
	s := newTestStore(t, Limits{MaxEntries: workers, MaxEntryBytes: 32, MaxBytes: workers * 32}, nil)
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			key := fmt.Sprint(worker)
			for i := range 100 {
				value := strings.Repeat(key, i%20)
				if err := s.Set("rules", key, []byte(value), time.Minute); err != nil {
					t.Errorf("Set(%q): %v", key, err)
					return
				}
				if got, ok := s.Get("rules", key); !ok || string(got) != value {
					t.Errorf("Get(%q) = %q, %v, want %q", key, got, ok, value)
					return
				}
			}
			if !s.Delete("rules", key) {
				t.Errorf("Delete(%q) failed", key)
			}
		})
	}
	wg.Wait()
	if len(s.entries) != 0 || len(s.expiring) != 0 || s.bytes != 0 {
		t.Fatal("concurrent deletes did not release quota")
	}
}
