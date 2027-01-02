package automation

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testVariableLimits() VariableLimits {
	return VariableLimits{
		Limits:        Limits{MaxEntries: 64, MaxEntryBytes: 1024, MaxBytes: 64 * 1024},
		MaxNamespaces: 3, MaxGrants: 8, MaxTTL: time.Hour,
	}
}

func testVariablePolicies() map[string]map[string]VariablePermission {
	return map[string]map[string]VariablePermission{
		"business": {"admin": VariableReadWrite, "viewer": VariableRead, "input": VariableWrite},
		"camera":   {"admin": VariableReadWrite, "device": VariableReadWrite},
	}
}

func newTestVariables(t testing.TB, limits VariableLimits, now func() time.Time) *Variables {
	t.Helper()
	v, err := NewVariables(limits, testVariablePolicies(), now)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func variableValue(typ VariableType, raw string) VariableValue {
	return VariableValue{Type: typ, JSON: json.RawMessage(raw)}
}

func setTestVariable(t testing.TB, v *Variables, namespace, key string, value VariableValue, ttl time.Duration) Variable {
	t.Helper()
	written, err := v.Set("admin", namespace, key, value, ttl)
	if err != nil {
		t.Fatal(err)
	}
	return written
}

func TestVariablesTypesAndOwnedValues(t *testing.T) {
	v := newTestVariables(t, testVariableLimits(), nil)
	for _, test := range []struct {
		typ  VariableType
		raw  string
		want string
	}{
		{VariableString, ` "设备温度" `, `"设备温度"`},
		{VariableNumber, ` 9007199254740993 `, `9007199254740993`},
		{VariableBool, ` true `, `true`},
		{VariableObject, ` {"temperature": 29, "ok": true} `, `{"temperature":29,"ok":true}`},
		{VariableArray, ` [1, "二", false, null] `, `[1,"二",false,null]`},
		{VariableNull, ` null `, `null`},
	} {
		t.Run(string(test.typ), func(t *testing.T) {
			input := variableValue(test.typ, test.raw)
			written := setTestVariable(t, v, "business", string(test.typ), input, time.Minute)
			if written.Type != test.typ || string(written.JSON) != test.want || written.Revision == 0 {
				t.Fatalf("Set = %+v, want type %s and JSON %s", written, test.typ, test.want)
			}
			input.JSON[0] = 'x'
			written.JSON[0] = 'x'
			got, ok, err := v.Get("viewer", "business", string(test.typ))
			if err != nil || !ok || string(got.JSON) != test.want {
				t.Fatalf("Get = %+v, %v, %v", got, ok, err)
			}
			got.JSON[0] = 'x'
			got, _, _ = v.Get("viewer", "business", string(test.typ))
			if string(got.JSON) != test.want {
				t.Fatal("Get exposed the stored JSON")
			}
		})
	}
	if v.history != nil || v.historyCount != 0 || v.historyBytes != 0 {
		t.Fatal("disabled history allocated storage")
	}
}

func TestVariablesNamespacePermissions(t *testing.T) {
	policies := testVariablePolicies()
	v, err := NewVariables(testVariableLimits(), policies, nil)
	if err != nil {
		t.Fatal(err)
	}
	policies["business"]["viewer"] = VariableReadWrite
	delete(policies, "camera")
	input := variableValue(VariableBool, `true`)
	if _, err := v.Set("input", "business", "ready", input, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.Get("input", "business", "ready"); err != ErrVariablePermission {
		t.Fatalf("write-only Get returned %v", err)
	}
	if _, err := v.Set("viewer", "business", "ready", input, time.Minute); err != ErrVariablePermission {
		t.Fatalf("read-only Set returned %v", err)
	}
	if _, _, err := v.CompareAndSwap("input", "business", "ready", 1, input, time.Minute); err != ErrVariablePermission {
		t.Fatalf("write-only CompareAndSwap returned %v", err)
	}
	if _, err := v.Increment("input", "business", "count", 1, time.Minute); err != ErrVariablePermission {
		t.Fatalf("write-only Increment returned %v", err)
	}
	if _, err := v.Delete("viewer", "business", "ready"); err != ErrVariablePermission {
		t.Fatalf("read-only Delete returned %v", err)
	}
	if _, err := v.History("input", "business", 0); err != ErrVariablePermission {
		t.Fatalf("write-only History returned %v", err)
	}
	for _, test := range [][2]string{{"device", "business"}, {"viewer", "camera"}, {"admin", "business/sub"}, {"unknown", "business"}, {"admin", ""}} {
		if _, _, err := v.Get(test[0], test[1], "ready"); err != ErrVariablePermission {
			t.Fatalf("Get(%q, %q) returned %v", test[0], test[1], err)
		}
	}
	if _, err := v.Set("device", "camera", "ready", input, time.Minute); err != nil {
		t.Fatalf("policy mutation affected camera grant: %v", err)
	}
	if deleted, err := v.Delete("input", "business", "ready"); err != nil || !deleted {
		t.Fatalf("write-only Delete = %v, %v", deleted, err)
	}
	if _, ok, err := v.Get("device", "camera", "ready"); err != nil || !ok {
		t.Fatalf("delete crossed namespaces: %v, %v", ok, err)
	}
}

func TestVariablesValidateLimitsAndPolicies(t *testing.T) {
	for name, change := range map[string]func(*VariableLimits){
		"namespaces":      func(l *VariableLimits) { l.MaxNamespaces = 0 },
		"grants":          func(l *VariableLimits) { l.MaxGrants = 0 },
		"ttl":             func(l *VariableLimits) { l.MaxTTL = 0 },
		"partial history": func(l *VariableLimits) { l.HistoryEntries = 1 },
		"negative history": func(l *VariableLimits) {
			l.HistoryEntries, l.HistoryBytes, l.HistoryTTL = -1, 256, time.Minute
		},
		"small history": func(l *VariableLimits) {
			l.HistoryEntries, l.HistoryBytes, l.HistoryTTL = 1, 255, time.Minute
		},
	} {
		t.Run(name, func(t *testing.T) {
			limits := testVariableLimits()
			change(&limits)
			if _, err := NewVariables(limits, testVariablePolicies(), nil); err != ErrVariableLimits {
				t.Fatalf("NewVariables = %v", err)
			}
		})
	}
	limits := testVariableLimits()
	limits.MaxEntries = 0
	if _, err := NewVariables(limits, testVariablePolicies(), nil); err != ErrInvalidLimits {
		t.Fatalf("invalid Store limits returned %v", err)
	}
	for _, policies := range []map[string]map[string]VariablePermission{
		{"a": {}, "b": {}, "c": {}, "d": {}},
		{"": {"admin": VariableRead}},
		{strings.Repeat("x", 129): {}},
		{"invalid\n": {}},
		{"a": {"": VariableRead}},
		{"a": {strings.Repeat("x", 129): VariableRead}},
		{"a": {"admin": 0}},
		{"a": {"admin": 4}},
	} {
		if _, err := NewVariables(testVariableLimits(), policies, nil); err != ErrVariablePolicy {
			t.Fatalf("NewVariables(%v) = %v", policies, err)
		}
	}
	limits = testVariableLimits()
	limits.MaxGrants = 4
	if _, err := NewVariables(limits, testVariablePolicies(), nil); err != ErrVariablePolicy {
		t.Fatalf("excessive grants returned %v", err)
	}
}

func TestVariablesValidateValuesAndKeys(t *testing.T) {
	v := newTestVariables(t, testVariableLimits(), nil)
	for _, test := range []struct {
		value VariableValue
		want  error
	}{
		{variableValue(VariableString, ``), ErrVariableJSON},
		{variableValue(VariableObject, `{`), ErrVariableJSON},
		{variableValue(VariableBool, `true false`), ErrVariableJSON},
		{variableValue(VariableNumber, `01`), ErrVariableJSON},
		{variableValue(VariableNumber, `NaN`), ErrVariableJSON},
		{VariableValue{Type: VariableString, JSON: []byte{'"', 0xff, '"'}}, ErrVariableJSON},
		{variableValue(VariableString, `42`), ErrVariableType},
		{variableValue("integer", `42`), ErrVariableType},
		{variableValue(VariableNumber, `"42"`), ErrVariableType},
		{variableValue(VariableString, strconv.Quote(strings.Repeat("x", 1024))), ErrEntryTooLarge},
	} {
		if _, err := v.Set("admin", "business", "value", test.value, time.Minute); err != test.want {
			t.Fatalf("Set(%q, %s) = %v, want %v", test.value.Type, test.value.JSON, err, test.want)
		}
	}
	for _, key := range []string{"", strings.Repeat("x", 129), "bad\n", string([]byte{0xff})} {
		if _, err := v.Set("admin", "business", key, variableValue(VariableBool, `true`), time.Minute); err != ErrInvalidKey {
			t.Fatalf("Set(%q) = %v", key, err)
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second, time.Hour + time.Nanosecond} {
		if _, err := v.Set("admin", "business", "value", variableValue(VariableBool, `true`), ttl); err != ErrVariableTTL {
			t.Fatalf("Set TTL %s = %v", ttl, err)
		}
		if _, err := v.Increment("admin", "business", "value", 1, ttl); err != ErrVariableTTL {
			t.Fatalf("Increment TTL %s = %v", ttl, err)
		}
	}
	if v.revision != 0 || len(v.store.entries) != 0 {
		t.Fatal("failed validation changed store state")
	}
}

func TestVariablesValidateSetHasNoSideEffects(t *testing.T) {
	v := newTestVariables(t, testVariableLimits(), nil)
	for _, test := range []struct {
		principal string
		namespace string
		key       string
		value     VariableValue
		ttl       time.Duration
		want      error
	}{
		{"admin", "business", "valid", VariableValue{Type: VariableNumber, JSON: []byte("42")}, time.Minute, nil},
		{"viewer", "business", "valid", VariableValue{Type: VariableNumber, JSON: []byte("42")}, time.Minute, ErrVariablePermission},
		{"admin", "business", "bad\nkey", VariableValue{Type: VariableNumber, JSON: []byte("42")}, time.Minute, ErrInvalidKey},
		{"admin", "business", "wrong_type", VariableValue{Type: VariableString, JSON: []byte("42")}, time.Minute, ErrVariableType},
		{"admin", "business", "bad_ttl", VariableValue{Type: VariableBool, JSON: []byte("true")}, 0, ErrVariableTTL},
	} {
		if err := v.ValidateSet(test.principal, test.namespace, test.key, test.value, test.ttl); err != test.want {
			t.Fatalf("ValidateSet(%q, %q) = %v, want %v", test.namespace, test.key, err, test.want)
		}
	}
	if v.revision != 0 || len(v.store.entries) != 0 || v.historyCount != 0 {
		t.Fatal("ValidateSet changed live state or history")
	}
}

func TestVariablesExpiryTypeAndQuotaAtomicity(t *testing.T) {
	now := time.Unix(100, 0)
	limits := testVariableLimits()
	limits.MaxEntries, limits.MaxBytes = 1, 30
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 4, 256, time.Minute
	v := newTestVariables(t, limits, func() time.Time { return now })
	first := setTestVariable(t, v, "business", "x", variableValue(VariableString, `"old"`), time.Minute)
	if _, err := v.Set("admin", "business", "x", variableValue(VariableNumber, `1`), time.Second); err != ErrVariableType {
		t.Fatalf("type replacement returned %v", err)
	}
	if _, err := v.Set("admin", "business", "x", variableValue(VariableString, `"too large for total budget"`), time.Second); err != ErrByteLimit {
		t.Fatalf("byte quota replacement returned %v", err)
	}
	if _, err := v.Set("admin", "business", "y", variableValue(VariableBool, `true`), time.Second); err != ErrEntryLimit {
		t.Fatalf("entry quota insert returned %v", err)
	}
	now = now.Add(time.Second)
	got, ok, err := v.Get("admin", "business", "x")
	if err != nil || !ok || got.Revision != first.Revision || !got.ExpiresAt.Equal(first.ExpiresAt) || string(got.JSON) != `"old"` || v.historyCount != 1 {
		t.Fatalf("failed writes changed live state: %+v, %v, %v", got, ok, err)
	}
	for range 100 {
		setTestVariable(t, v, "business", "x", variableValue(VariableString, `"new"`), time.Second)
	}
	if len(v.store.expiring) != 1 {
		t.Fatal("renewals grew the expiry heap")
	}
	now = now.Add(time.Second)
	if _, ok, err := v.Get("admin", "business", "x"); err != nil || ok {
		t.Fatalf("expiry boundary Get = %v, %v", ok, err)
	}
	if v.store.bytes != 0 || len(v.store.expiring) != 0 {
		t.Fatal("expired entry retained quota or expiry state")
	}
	written := setTestVariable(t, v, "business", "x", variableValue(VariableNumber, `1`), time.Hour)
	if written.Type != VariableNumber || written.Revision <= first.Revision {
		t.Fatalf("expired key failed to accept a new type and revision: %+v", written)
	}
}

func TestVariablesCompareAndSwapAndABA(t *testing.T) {
	now := time.Unix(100, 0)
	v := newTestVariables(t, testVariableLimits(), func() time.Time { return now })
	value := variableValue(VariableNumber, `1`)
	first, swapped, err := v.CompareAndSwap("admin", "business", "x", 0, value, time.Minute)
	if err != nil || !swapped {
		t.Fatalf("create CAS = %v, %v", swapped, err)
	}
	now = now.Add(time.Second)
	if got, swapped, err := v.CompareAndSwap("admin", "business", "x", 0, value, time.Hour); err != nil || swapped || got.Revision != 0 {
		t.Fatalf("mismatch CAS = %+v, %v, %v", got, swapped, err)
	}
	got, _, _ := v.Get("admin", "business", "x")
	if !got.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatal("CAS mismatch refreshed TTL")
	}
	second, swapped, err := v.CompareAndSwap("admin", "business", "x", first.Revision, variableValue(VariableNumber, `2`), time.Second)
	if err != nil || !swapped || second.Revision <= first.Revision {
		t.Fatalf("replacement CAS = %+v, %v, %v", second, swapped, err)
	}
	now = now.Add(time.Second)
	third, swapped, err := v.CompareAndSwap("admin", "business", "x", 0, value, time.Minute)
	if err != nil || !swapped || third.Revision <= second.Revision {
		t.Fatalf("CAS after expiry = %+v, %v, %v", third, swapped, err)
	}
	if _, swapped, err := v.CompareAndSwap("admin", "business", "x", second.Revision, value, time.Minute); err != nil || swapped {
		t.Fatalf("stale CAS after expiry = %v, %v", swapped, err)
	}
	if deleted, err := v.Delete("admin", "business", "x"); err != nil || !deleted {
		t.Fatal("Delete failed")
	}
	fourth := setTestVariable(t, v, "business", "x", value, time.Minute)
	if fourth.Revision <= third.Revision {
		t.Fatal("delete and recreation reused a revision")
	}
	if _, swapped, err := v.CompareAndSwap("admin", "business", "x", third.Revision, value, time.Minute); err != nil || swapped {
		t.Fatalf("stale CAS after delete = %v, %v", swapped, err)
	}
}

func TestVariablesIncrementRangePrecisionAndTTL(t *testing.T) {
	now := time.Unix(100, 0)
	v := newTestVariables(t, testVariableLimits(), func() time.Time { return now })
	for _, test := range []struct {
		raw   string
		delta int64
		want  string
		err   error
	}{
		{"9007199254740993", 1, "9007199254740994", nil},
		{"9223372036854775807", 1, "", ErrVariableOverflow},
		{"-9223372036854775808", -1, "", ErrVariableOverflow},
		{"0", math.MinInt64, "-9223372036854775808", nil},
		{"0", math.MaxInt64, "9223372036854775807", nil},
		{"1.5", 1, "", ErrVariableInteger},
		{"1e3", 1, "", ErrVariableInteger},
		{"9223372036854775808", -1, "", ErrVariableInteger},
	} {
		t.Run(test.raw+"/"+strconv.FormatInt(test.delta, 10), func(t *testing.T) {
			v.Delete("admin", "business", "count")
			first := setTestVariable(t, v, "business", "count", variableValue(VariableNumber, test.raw), time.Second)
			written, err := v.Increment("admin", "business", "count", test.delta, time.Minute)
			if err != test.err {
				t.Fatalf("Increment = %v, want %v", err, test.err)
			}
			if err == nil {
				if string(written.JSON) != test.want || !written.ExpiresAt.Equal(now.Add(time.Minute)) {
					t.Fatalf("Increment = %+v, want %s", written, test.want)
				}
				return
			}
			current, _, _ := v.Get("admin", "business", "count")
			if current.Revision != first.Revision || !current.ExpiresAt.Equal(first.ExpiresAt) || string(current.JSON) != test.raw {
				t.Fatal("failed increment changed live state")
			}
		})
	}
	missing, err := v.Increment("admin", "business", "missing", -3, time.Minute)
	if err != nil || string(missing.JSON) != "-3" {
		t.Fatalf("missing Increment = %+v, %v", missing, err)
	}
	setTestVariable(t, v, "business", "wrong", variableValue(VariableString, `"text"`), time.Minute)
	if _, err := v.Increment("admin", "business", "wrong", 1, time.Minute); err != ErrVariableType {
		t.Fatalf("non-number Increment returned %v", err)
	}
}

func TestVariablesHistoryBoundsIsolationAndExpiry(t *testing.T) {
	now := time.Unix(100, 0)
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 3, 256, time.Minute
	v := newTestVariables(t, limits, func() time.Time { return now })
	for i := range 5 {
		if _, err := v.Increment("admin", "business", "count", 1, time.Second); err != nil {
			t.Fatal(err)
		}
		if v.historyCount != min(i+1, 3) {
			t.Fatalf("history retained %d events", v.historyCount)
		}
	}
	changes, err := v.History("viewer", "business", 0)
	if err != nil || len(changes) != 3 || changes[0].Revision != 3 || changes[2].Revision != 5 || changes[2].Operation != VariableChangeIncrement {
		t.Fatalf("History = %+v, %v", changes, err)
	}
	changes[0].Value.JSON[0] = 'x'
	changes[0].Value.Type = VariableString
	changes, _ = v.History("viewer", "business", 3)
	if len(changes) != 2 || string(changes[0].Value.JSON) != "4" {
		t.Fatalf("History after revision = %+v", changes)
	}
	changes, _ = v.History("viewer", "business", 0)
	if changes[0].Value.Type != VariableNumber || string(changes[0].Value.JSON) != "3" {
		t.Fatal("History exposed its retained value")
	}
	setTestVariable(t, v, "camera", "secret", variableValue(VariableBool, `true`), time.Hour)
	changes, _ = v.History("viewer", "business", 0)
	if len(changes) != 2 {
		t.Fatalf("namespace filter returned %+v", changes)
	}
	if _, err := v.Delete("admin", "business", "count"); err != nil {
		t.Fatal(err)
	}
	changes, _ = v.History("viewer", "business", 0)
	last := changes[len(changes)-1]
	if last.Operation != VariableChangeDelete || last.Value != nil || !last.ExpiresAt.IsZero() {
		t.Fatalf("delete event = %+v", last)
	}
	now = now.Add(time.Minute)
	changes, err = v.History("viewer", "business", 0)
	if err != nil || len(changes) != 0 || v.historyBytes != 0 || v.historyCount != 0 {
		t.Fatalf("expired History = %+v, %v", changes, err)
	}
	for _, change := range v.history {
		if change.Value != nil || change.Namespace != "" || change.Key != "" {
			t.Fatal("expired history retained a reference")
		}
	}
	if _, ok, err := v.Get("admin", "camera", "secret"); err != nil || !ok {
		t.Fatal("history expiry affected a live variable")
	}
}

func TestVariablesHistoryByteBudgetAndOmittedValues(t *testing.T) {
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 20, 256, time.Minute
	v := newTestVariables(t, limits, nil)
	value := variableValue(VariableString, strconv.Quote(strings.Repeat("x", 100)))
	for range 10 {
		setTestVariable(t, v, "business", "value", value, time.Minute)
	}
	changes, _ := v.History("viewer", "business", 0)
	if len(changes) != 2 || v.historyBytes > limits.HistoryBytes {
		t.Fatalf("byte quota retained %d changes and %d bytes", len(changes), v.historyBytes)
	}
	large := variableValue(VariableString, strconv.Quote(strings.Repeat("y", 300)))
	written := setTestVariable(t, v, "business", "value", large, time.Minute)
	changes, _ = v.History("viewer", "business", written.Revision-1)
	if len(changes) != 1 || !changes[0].ValueOmitted || changes[0].Value.Type != VariableString || changes[0].Value.JSON != nil {
		t.Fatalf("oversized history value = %+v", changes)
	}
	got, _, _ := v.Get("viewer", "business", "value")
	if string(got.JSON) != string(large.JSON) {
		t.Fatal("history truncation changed the live value")
	}
}

func TestVariablesRevisionExhaustionPreservesState(t *testing.T) {
	v := newTestVariables(t, testVariableLimits(), nil)
	first := setTestVariable(t, v, "business", "count", variableValue(VariableNumber, `1`), time.Minute)
	v.revision = math.MaxUint64
	if _, err := v.Set("admin", "business", "count", variableValue(VariableNumber, `2`), time.Minute); err != ErrVariableRevision {
		t.Fatalf("Set at revision exhaustion returned %v", err)
	}
	if _, err := v.Increment("admin", "business", "count", 1, time.Minute); err != ErrVariableRevision {
		t.Fatalf("Increment at revision exhaustion returned %v", err)
	}
	if _, swapped, err := v.CompareAndSwap("admin", "business", "count", first.Revision, variableValue(VariableNumber, `2`), time.Minute); err != ErrVariableRevision || swapped {
		t.Fatalf("CAS at revision exhaustion = %v, %v", swapped, err)
	}
	if deleted, err := v.Delete("admin", "business", "count"); err != ErrVariableRevision || deleted {
		t.Fatalf("Delete at revision exhaustion = %v, %v", deleted, err)
	}
	got, _, _ := v.Get("admin", "business", "count")
	if got.Revision != first.Revision || string(got.JSON) != "1" || !got.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatal("revision exhaustion changed the live value")
	}
}

func TestVariablesConcurrentAtomicUpdates(t *testing.T) {
	for _, operation := range []string{"increment", "cas"} {
		t.Run(operation, func(t *testing.T) {
			limits := testVariableLimits()
			limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 8, 1024, time.Minute
			v := newTestVariables(t, limits, nil)
			const workers = 8
			const rounds = 100
			var wg sync.WaitGroup
			for range workers {
				wg.Go(func() {
					for range rounds {
						if operation == "increment" {
							if _, err := v.Increment("admin", "business", "count", 1, time.Minute); err != nil {
								t.Error(err)
								return
							}
							continue
						}
						for {
							current, ok, err := v.Get("admin", "business", "count")
							if err != nil {
								t.Error(err)
								return
							}
							var number int
							if ok {
								number, err = strconv.Atoi(string(current.JSON))
								if err != nil {
									t.Error(err)
									return
								}
							}
							_, swapped, err := v.CompareAndSwap("admin", "business", "count", current.Revision, variableValue(VariableNumber, strconv.Itoa(number+1)), time.Minute)
							if err != nil {
								t.Error(err)
								return
							}
							if swapped {
								break
							}
						}
					}
				})
			}
			wg.Wait()
			got, ok, err := v.Get("admin", "business", "count")
			if err != nil || !ok || string(got.JSON) != strconv.Itoa(workers*rounds) || got.Revision != workers*rounds {
				t.Fatalf("lost atomic update: %+v, %v, %v", got, ok, err)
			}
			if len(v.store.expiring) != 1 || v.historyCount != limits.HistoryEntries || v.historyBytes > limits.HistoryBytes {
				t.Fatal("concurrent updates exceeded retention limits")
			}
		})
	}
}

func BenchmarkVariablesIncrement(b *testing.B) {
	for _, history := range []bool{false, true} {
		b.Run(fmt.Sprintf("history=%v", history), func(b *testing.B) {
			limits := testVariableLimits()
			if history {
				limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 16, 1024, time.Minute
			}
			v := newTestVariables(b, limits, nil)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := v.Increment("admin", "business", "count", 1, time.Minute); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestVariablesHistoryWatchScopedAndIndependentOfDurableRevision(t *testing.T) {
	now := time.Unix(100, 0)
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 2, 256, time.Minute
	var snapshot VariableSnapshot
	commit := func(value VariableSnapshot) error { snapshot = value; return nil }
	v := newTestVariables(t, limits, func() time.Time { return now })
	if err := v.EnablePersistence("viewer", snapshot, commit); err != ErrVariablePermission {
		t.Fatalf("partial grant accepted snapshot installation: %v", err)
	}
	if err := v.EnablePersistence("admin", snapshot, commit); err != nil {
		t.Fatal(err)
	}
	first := setTestVariable(t, v, "business", "count", variableValue(VariableNumber, "1"), time.Second)
	before, err := v.ObserveHistory("viewer", "business", 1, "", true)
	if err != nil || before.Wake == nil || before.Persistent {
		t.Fatalf("unexpected default watch: %+v, %v", before, err)
	}
	camera := setTestVariable(t, v, "camera", "count", variableValue(VariableNumber, "2"), time.Minute)
	select {
	case <-before.Wake:
		t.Fatal("unrelated camera write woke business observer")
	default:
	}
	scopes, _ := v.Scopes("viewer")
	if len(scopes) != 1 || scopes[0].Namespace != "business" || scopes[0].Entries != 1 || scopes[0].Access != VariableRead {
		t.Fatalf("ungranted namespace appeared in usage: %+v", scopes)
	}
	if _, err := v.ObserveHistory("viewer", "camera", 0, "", true); err != ErrVariablePermission {
		t.Fatalf("ungranted observer returned %v", err)
	}
	page, err := v.ObserveHistory("viewer", "business", 1, "", true)
	if err != nil || page.Wake == nil || page.Latest != 1 || page.Expiry != time.Second || page.Gap || page.Epoch == "" {
		t.Fatalf("bad first watch: %+v, %v", page, err)
	}
	setTestVariable(t, v, "camera", "count", variableValue(VariableNumber, "3"), time.Minute)
	select {
	case <-page.Wake:
	default:
		t.Fatal("shared capacity eviction did not wake the affected observer")
	}
	page, err = v.ObserveHistory("viewer", "business", 1, page.Epoch, true)
	if err != nil || page.Pruned != 1 || page.Latest != 1 || len(page.Changes) != 0 || page.Wake == nil || page.Gap {
		t.Fatalf("prune notification exposed unrelated changes: %+v, %v", page, err)
	}
	now = now.Add(time.Second)
	expiry, err := v.ObserveHistory("viewer", "business", 1, page.Epoch, false)
	if err != nil || len(expiry.Changes) != 1 || expiry.Changes[0].Operation != VariableChangeExpire || expiry.Changes[0].Sequence != 2 || expiry.Changes[0].Revision != first.Revision {
		t.Fatalf("bad expiry response: %+v, %v", expiry, err)
	}
	select {
	case <-page.Wake:
	default:
		t.Fatal("expiry did not wake observer")
	}
	if len(snapshot.Values) != 2 || snapshot.Revision != camera.Revision+1 {
		t.Fatalf("expiry should not commit disk I/O or consume durable revision: %+v", snapshot)
	}
	restarted := newTestVariables(t, limits, func() time.Time { return now })
	if err := restarted.EnablePersistence("admin", snapshot, commit); err != nil {
		t.Fatal(err)
	}
	fresh := setTestVariable(t, restarted, "business", "count", variableValue(VariableNumber, "4"), time.Minute)
	reset, err := restarted.ObserveHistory("viewer", "business", 2, page.Epoch, true)
	if err != nil || !reset.Gap || !reset.Reset || reset.Epoch == page.Epoch || reset.Latest != 1 || len(reset.Changes) != 1 || reset.Wake != nil || fresh.Revision != camera.Revision+2 {
		t.Fatalf("reset or durable revision incorrect: %+v %v, revision %d", reset, err, fresh.Revision)
	}
	got, found, err := restarted.Get("device", "camera", "count")
	if err != nil || !found || string(got.JSON) != "3" {
		t.Fatalf("second namespace lost after restart: %+v %v %v", got, found, err)
	}
	for range 3 {
		setTestVariable(t, restarted, "business", "count", variableValue(VariableNumber, "5"), time.Minute)
	}
	bounded, err := restarted.ObserveHistory("viewer", "business", 1, reset.Epoch, false)
	if err != nil || !bounded.Gap || bounded.Reset || bounded.Latest != 4 || bounded.Pruned != 2 || len(bounded.Changes) != 2 || bounded.Changes[0].Sequence != 3 {
		t.Fatalf("history did not expose its capacity gap: %+v %v", bounded, err)
	}
	upToDate, err := restarted.ObserveHistory("viewer", "business", 4, reset.Epoch, false)
	if err != nil || upToDate.Gap || upToDate.Pruned != 2 || len(upToDate.Changes) != 0 {
		t.Fatalf("up-to-date observer cannot detect purged cached rows: %+v %v", upToDate, err)
	}
}

func TestVariablesHistoryPersistenceScopedAndAtomic(t *testing.T) {
	now := time.Unix(100, 0)
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 8, 512, time.Minute
	var snapshot VariableSnapshot
	var fail error
	commit := func(next VariableSnapshot) error {
		if fail == nil {
			snapshot = next
		}
		return fail
	}
	restart := func() *Variables {
		t.Helper()
		store := newTestVariables(t, limits, func() time.Time { return now })
		if err := store.EnablePersistence("admin", snapshot, commit); err != nil {
			t.Fatal(err)
		}
		return store
	}
	v := restart()
	for _, actor := range []struct{ principal, namespace string }{{"viewer", "business"}, {"input", "business"}, {"device", "camera"}, {"admin", "unlisted"}} {
		if err := v.SetHistoryPersistence(actor.principal, actor.namespace, true); err != ErrVariablePermission {
			t.Fatalf("history settings accepted %+v: %v", actor, err)
		}
	}
	setTestVariable(t, v, "business", "counter", variableValue(VariableNumber, "1"), time.Minute)
	if len(snapshot.History) != 0 || len(snapshot.HistoryNamespaces) != 0 {
		t.Fatal("live snapshot implicitly retained history")
	}
	before, _ := v.ObserveHistory("viewer", "business", 1, "", true)
	camera, _ := v.ObserveHistory("device", "camera", 0, "", true)
	setPolicy := func(enabled bool) {
		t.Helper()
		if err := v.SetHistoryPersistence("admin", "business", enabled); err != nil {
			t.Fatal(err)
		}
	}
	setPolicy(true)
	select {
	case <-before.Wake:
	default:
		t.Fatal("policy edit did not wake the corresponding namespace")
	}
	select {
	case <-camera.Wake:
		t.Fatal("policy edit notified an unrelated namespace")
	default:
	}
	if len(snapshot.HistoryNamespaces) != 1 || snapshot.HistoryNamespaces[0] != "business" || len(snapshot.History) != 0 || snapshot.Revision != 1 {
		t.Fatal("opt-in copied earlier rows or changed the revision")
	}
	setTestVariable(t, v, "camera", "counter", variableValue(VariableNumber, "2"), time.Minute)
	last := setTestVariable(t, v, "business", "counter", variableValue(VariableNumber, "9007199254740993"), time.Minute)
	fail = errors.New("snapshot write failed")
	if err := v.SetHistoryPersistence("admin", "business", false); err != fail {
		t.Fatalf("missing policy commit error: %v", err)
	}
	if deleted, err := v.Delete("admin", "business", "counter"); deleted || err != fail {
		t.Fatal("failed delete reported success")
	}
	page, _ := v.ObserveHistory("viewer", "business", 1, before.Epoch, false)
	if page.Reset || !page.Persistent || len(page.Changes) != 1 || page.Changes[0].Revision != last.Revision || len(snapshot.History) != 1 {
		t.Fatalf("failed operations changed history: %+v", page)
	}
	fail = nil
	if deleted, err := v.Delete("admin", "business", "counter"); !deleted || err != nil {
		t.Fatalf("delete retry: %v, %v", deleted, err)
	}
	v = restart()
	page, _ = v.ObserveHistory("viewer", "business", 2, before.Epoch, false)
	if !page.Persistent || !page.Reset || !page.Gap || page.Latest != 2 || len(page.Changes) != 2 || string(page.Changes[0].Value.JSON) != "9007199254740993" || page.Changes[1].Operation != VariableChangeDelete {
		t.Fatalf("restart lost retained changes or reused a cursor: %+v", page)
	}
	if _, ok, _ := v.Get("admin", "business", "counter"); ok {
		t.Fatal("history resurrected a deleted variable")
	}
	if observed, _ := v.ObserveHistory("device", "camera", 0, "", false); observed.Persistent || len(observed.Changes) != 0 {
		t.Fatal("opt-in leaked into camera namespace")
	}
	setPolicy(false)
	if len(snapshot.History) != 0 || len(snapshot.HistoryNamespaces) != 0 || snapshot.Revision != last.Revision+1 {
		t.Fatal("disable left historical data on disk or changed the revision")
	}
	setPolicy(true)
	setTestVariable(t, v, "business", "new", variableValue(VariableBool, "true"), time.Minute)
	if len(snapshot.History) != 1 || snapshot.History[0].Key != "new" || v.historyCount != 3 {
		t.Fatal("re-enabling copied disabled history or removed transient history")
	}
}

func TestVariablesHistoryPersistenceExpiryAndBounds(t *testing.T) {
	start := time.Unix(100, 0)
	now := start
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 3, 256, time.Minute
	var disk VariableSnapshot
	commit := func(next VariableSnapshot) error { disk = next; return nil }
	restart := func() *Variables {
		t.Helper()
		store := newTestVariables(t, limits, func() time.Time { return now })
		if err := store.EnablePersistence("admin", disk, commit); err != nil {
			t.Fatal(err)
		}
		return store
	}
	v := restart()
	if err := v.SetHistoryPersistence("admin", "business", true); err != nil {
		t.Fatal(err)
	}
	setTestVariable(t, v, "business", "big", variableValue(VariableString, strconv.Quote(strings.Repeat("x", 400))), time.Hour)
	if len(disk.History) != 1 || !disk.History[0].ValueOmitted || disk.History[0].Value.JSON != nil {
		t.Fatal("oversized value escaped the historical byte limit")
	}
	setTestVariable(t, v, "business", "later", variableValue(VariableNumber, "2"), 12*time.Second)
	setTestVariable(t, v, "business", "early", variableValue(VariableNumber, "1"), 4*time.Second)
	setTestVariable(t, v, "camera", "other", variableValue(VariableNumber, "3"), time.Second)
	if len(disk.History) != 2 || disk.History[0].Key != "later" {
		t.Fatal("disk did not mirror eviction by an unarchived namespace")
	}
	now = start.Add(20 * time.Second)
	for _, store := range []*Variables{v, restart()} {
		page, err := store.ObserveHistory("admin", "business", 0, "", false)
		if err != nil || len(page.Changes) < 2 {
			t.Fatalf("expiry history missing: %+v, %v", page, err)
		}
		for i, change := range page.Changes[len(page.Changes)-2:] {
			if change.Operation != VariableChangeExpire || !change.At.Equal(start.Add([]time.Duration{4 * time.Second, 12 * time.Second}[i])) || !change.At.Equal(change.ExpiresAt) {
				t.Fatalf("incorrect expiry order or absolute time: %+v", page)
			}
		}
	}
	now = start.Add(70 * time.Second)
	v = restart()
	page, _ := v.ObserveHistory("admin", "business", 0, "", false)
	if len(page.Changes) != 1 || page.Changes[0].Key != "later" {
		t.Fatal("historical TTL was extended during restart")
	}
	now = start.Add(72 * time.Second)
	page, _ = v.ObserveHistory("admin", "business", page.Latest, page.Epoch, false)
	if page.Pruned != 1 || len(page.Changes) != 0 {
		t.Fatal("observer retained an expired event")
	}
}

func TestVariablesHistoryRejectsInvalidSnapshots(t *testing.T) {
	now := time.Unix(100, 0)
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 2, 256, time.Minute
	for name, mutate := range map[string]func(*VariableSnapshot){
		"unknown namespace": func(s *VariableSnapshot) { s.HistoryNamespaces = []string{"unlisted"} },
		"duplicate scope":   func(s *VariableSnapshot) { s.HistoryNamespaces = []string{"business", "business"} },
		"unlisted history":  func(s *VariableSnapshot) { s.HistoryNamespaces = []string{"camera"} },
		"excess rows":       func(s *VariableSnapshot) { s.History = append(s.History, s.History[0], s.History[0]) },
		"excess bytes": func(s *VariableSnapshot) {
			*s.History[0].Value = variableValue(VariableString, strconv.Quote(strings.Repeat("x", 300)))
		},
		"unknown operation": func(s *VariableSnapshot) { s.History[0].Operation = "bad" },
		"omitted value":     func(s *VariableSnapshot) { s.History[0].ValueOmitted = true },
		"delete with value": func(s *VariableSnapshot) { s.History[0].Operation = VariableChangeDelete },
		"revision":          func(s *VariableSnapshot) { s.History[0].Revision = s.Revision + 1 },
		"duplicate write":   func(s *VariableSnapshot) { s.History = append(s.History, s.History[0]) },
		"too long TTL":      func(s *VariableSnapshot) { s.History[0].ExpiresAt = now.Add(2 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			value := variableValue(VariableNumber, "2")
			snapshot := VariableSnapshot{Revision: 1, HistoryNamespaces: []string{"business"}, History: []VariableChange{{
				Namespace: "business", Key: "counter", Operation: VariableChangeSet, Revision: 1, Value: &value, At: now, ExpiresAt: now.Add(time.Minute),
			}}}
			mutate(&snapshot)
			v := newTestVariables(t, limits, func() time.Time { return now })
			if err := v.EnablePersistence("admin", snapshot, func(VariableSnapshot) error { return nil }); err == nil || v.commit != nil || v.historyCount != 0 {
				t.Fatal("invalid history accepted or partially installed")
			}
		})
	}
}
