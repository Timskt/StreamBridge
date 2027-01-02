package automation

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func collectionInput(op VariableOperation, key, item string, capacity int) VariableMutation {
	m := VariableMutation{Principal: "admin", Namespace: "business", Key: key, Operation: op, TTL: time.Minute, Capacity: capacity}
	if item != "" {
		m.Value = variableValue(variableJSONType([]byte(item)), item)
	}
	return m
}

func TestVariablesSetExactEqualityAndNoOp(t *testing.T) {
	now := time.Unix(200, 0)
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 16, 2048, time.Hour
	v := newTestVariables(t, limits, func() time.Time { return now })
	old := setTestVariable(t, v, "business", "devices", variableValue(VariableArray, `[1,"1",true,"\u4e2d",9007199254740993,null]`), time.Minute)
	now = now.Add(3 * time.Second)
	for _, item := range []string{`1.0`, `1e0`, `"1"`, `"中"`, `true`, `9007199254740993.0`, `null`} {
		result := v.ApplyMutation(collectionInput(VariableSetAdd, "devices", item, 6))
		if result.Err != nil || result.Applied || result.Value.Revision != old.Revision || !result.Value.ExpiresAt.Equal(old.ExpiresAt) || string(result.Value.JSON) != string(old.JSON) {
			t.Fatal("duplicate changed value, expiry or revision", item, result.Err)
		}
		result.Value.JSON[0] = '!'
	}
	if result := v.ApplyMutation(collectionInput(VariableSetAdd, "devices", `9007199254740992`, 6)); result.Err != ErrVariableFull {
		t.Fatal("full set accepted a distinct exact integer", result.Err)
	}
	if result := v.ApplyMutation(collectionInput(VariableSetRemove, "devices", `1.00`, 0)); result.Err != nil || string(result.Value.JSON) != `["1",true,"\u4e2d",9007199254740993,null]` {
		t.Fatal("numeric removal affected another value", result.Err)
	}
	result := v.ApplyMutation(collectionInput(VariableSetAdd, "devices", `9007199254740992`, 6))
	if result.Err != nil || !result.Applied || string(result.Value.JSON) != `["1",true,"\u4e2d",9007199254740993,null,9007199254740992]` {
		t.Fatal("added integer lost precision", result.Err)
	}
	if missing := v.ApplyMutation(collectionInput(VariableSetRemove, "missing", "1", 0)); missing.Applied || missing.Err != nil || missing.Value.Revision != 0 {
		t.Fatal("missing removal created a variable")
	}
	if history, err := v.History("viewer", "business", 0); err != nil || len(history) != 3 || history[1].Operation != VariableSetRemove || history[2].Operation != VariableSetAdd {
		t.Fatal("unexpected history", err)
	}
	for _, raw := range []string{`[1,1.0]`, `[{}]`, `[[]]`, `[1e100]`} {
		setTestVariable(t, v, "business", "devices", variableValue(VariableArray, raw), time.Minute)
		if changed := v.ApplyMutation(collectionInput(VariableSetRemove, "devices", "1", 0)); changed.Err != ErrVariableCollection {
			t.Fatal("non-set accepted", raw)
		}
	}
}

func TestVariablesQueueAtomicCASAndOwnership(t *testing.T) {
	v := newTestVariables(t, testVariableLimits(), nil)
	push := collectionInput(VariableQueuePush, "orders", `{"id":9007199254740993,"name":"<库存>"}`, 100)
	push.CheckRevision = true
	first := v.ApplyMutation(push)
	if first.Err != nil || !first.Applied || first.Value.Revision != 1 {
		t.Fatal("initial CAS failed", first.Err)
	}
	if result := v.ApplyMutation(push); result.Err != ErrVariableConflict || result.Value.Revision != 0 {
		t.Fatal("stale CAS was accepted")
	}
	pop := collectionInput(VariableQueuePop, "orders", "", 0)
	for _, principal := range []string{"input", "viewer", "unknown"} {
		for _, command := range []VariableMutation{push, pop} {
			command.Principal = principal
			if r := v.ApplyMutation(command); r.Err != ErrVariablePermission || r.Value.JSON != nil || r.Popped != nil {
				t.Fatal("unauthorized result returned")
			}
		}
	}
	pop.CheckRevision, pop.ExpectedRevision = true, first.Value.Revision
	var group sync.WaitGroup
	results := make(chan VariableMutationResult, 32)
	for range cap(results) {
		group.Go(func() { results <- v.ApplyMutation(pop) })
	}
	group.Wait()
	close(results)
	pops := 0
	for result := range results {
		if result.Err == ErrVariableConflict && result.Popped == nil {
			continue
		}
		if result.Err != nil || !result.Applied || string(result.Popped) != string(push.Value.JSON) || string(result.Value.JSON) != "[]" {
			t.Fatal("bad CAS pop", result.Err)
		}
		result.Popped[0], result.Value.JSON[0] = '!', '!'
		pops++
	}
	if pops != 1 {
		t.Fatalf("observed %d successful pops", pops)
	}
	pop.CheckRevision, pop.ExpectedRevision = false, 0
	if result := v.ApplyMutation(pop); result.Err != nil || result.Applied || result.Popped != nil || result.Value.Revision != 2 || string(result.Value.JSON) != "[]" {
		t.Fatal("empty pop changed state", result.Err)
	}
	for i := range 100 {
		group.Go(func() {
			if result := v.ApplyMutation(collectionInput(VariableQueuePush, "orders", strconv.Itoa(i), 100)); result.Err != nil {
				t.Error("concurrent push", result.Err)
			}
		})
	}
	group.Wait()
	if result := v.ApplyMutation(collectionInput(VariableQueuePush, "orders", "0", 100)); result.Err != ErrVariableFull {
		t.Fatal("overfull FIFO", result.Err)
	}
	seen := map[string]bool{}
	for range 100 {
		result := v.ApplyMutation(pop)
		if result.Err != nil || !result.Applied || seen[string(result.Popped)] {
			t.Fatal("lost or repeated item", result.Err)
		}
		seen[string(result.Popped)] = true
	}
}

func TestVariablesCollectionSnapshotCommitAndRollback(t *testing.T) {
	now := time.Unix(200, 0)
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 16, 4096, time.Hour
	var stored []byte
	var failure error
	restart := func() *Variables {
		t.Helper()
		v := newTestVariables(t, limits, func() time.Time { return now })
		var previous VariableSnapshot
		if stored != nil {
			if err := json.Unmarshal(stored, &previous); err != nil {
				t.Fatal(err)
			}
		}
		err := v.EnablePersistence("admin", previous, func(snapshot VariableSnapshot) error {
			if failure != nil {
				return failure
			}
			var err error
			stored, err = json.Marshal(snapshot)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := restart()
	if err := v.SetHistoryPersistence("admin", "business", true); err != nil {
		t.Fatal(err)
	}
	window := collectionInput(VariableWindowAdd, "temp", "85.6", 300)
	window.WindowSeconds = 10
	pop := collectionInput(VariableQueuePop, "orders", "", 0)
	commands := []VariableMutation{
		collectionInput(VariableQueuePush, "orders", "null", 2),
		collectionInput(VariableQueuePush, "orders", `{"n":9007199254740993}`, 2),
		pop,
		collectionInput(VariableSetAdd, "online", `"item"`, 1),
		collectionInput(VariableSetRemove, "online", `"item"`, 0),
		collectionInput(VariableRingPush, "latest", "0", 2),
		collectionInput(VariableRingPush, "latest", "1", 2),
		collectionInput(VariableRingPush, "latest", "2", 2),
		window,
	}
	for i, result := range v.ApplyPersistentBatch(commands) {
		if result.Err != nil || !result.Applied || i == 2 && string(result.Popped) != "null" || i == 7 && string(result.Value.JSON) != "[1,2]" {
			t.Fatal("unexpected batch result", i, result.Err)
		}
	}
	failure = errors.New("offline")
	if result := v.ApplyMutation(pop); result.Err != failure || result.Popped != nil || result.Applied {
		t.Fatal("failed durable pop became visible")
	}
	for _, result := range v.ApplyPersistentBatch([]VariableMutation{pop, window}) {
		if result.Err != failure || result.Popped != nil || result.Applied {
			t.Fatal("failed durable batch became visible")
		}
	}
	failure = nil
	now = now.Add(-time.Second)
	v = restart()
	value, ok, err := v.Get("viewer", "business", "temp")
	if err != nil || !ok || !value.WindowStats(now).ClockSkew || v.ApplyMutation(window).Err != ErrVariableClock {
		t.Fatal("restart with earlier clock accepted a future sample")
	}
	now = now.Add(11 * time.Second)
	v = restart()
	page, err := v.ObserveHistory("viewer", "business", 0, "", false)
	if err != nil || !page.Persistent || len(page.Changes) != len(commands) {
		t.Fatal("history changed during restore", err)
	}
	for i, change := range page.Changes {
		if change.Operation != commands[i].Operation {
			t.Fatal("wrong operation after restore", i)
		}
	}
	value, _, _ = v.Get("viewer", "business", "temp")
	if stats := value.WindowStats(now); stats.Count != 0 || stats.Sum != "0" || stats.Min != "" || stats.Average != "" {
		t.Fatal("expired samples visible", stats)
	}
	if result := v.ApplyMutation(window); result.Err != nil || result.Value.WindowStats(now).Count != 1 {
		t.Fatal("window restart", result.Err)
	}
	if result := v.ApplyMutation(pop); result.Err != nil || string(result.Popped) != `{"n":9007199254740993}` {
		t.Fatal("durable queue lost data", result.Err)
	}
}

func TestVariablesWindowRealDecimalsAtOneHertz(t *testing.T) {
	now := time.Unix(1780000000, 0)
	limits := testVariableLimits()
	limits.MaxEntryBytes = 4096
	v := newTestVariables(t, limits, func() time.Time { return now })
	m := collectionInput(VariableWindowAdd, "temperature", "0", 300)
	m.WindowSeconds, m.TTL = 300, time.Hour
	for i := 0; i < 300; i++ {
		m.Value.JSON = json.RawMessage(fmt.Sprintf("23.%06d", i))
		result := v.ApplyMutation(m)
		if result.Err != nil {
			t.Fatalf("sample %d: %v", i+1, result.Err)
		}
		now = now.Add(time.Second)
	}
	sample, ok, err := v.Get("viewer", "business", "temperature")
	if err != nil || !ok {
		t.Fatal("missing samples", err)
	}
	bytes := len(sample.JSON) + variableRevisionBytes + len(m.Namespace) + len(m.Key)
	t.Logf("1Hz 300 samples with 6 fractional digits: %d / %d B including namespace, key and revision", bytes, limits.MaxEntryBytes)
	stats := sample.WindowStats(now.Add(-time.Millisecond))
	if bytes > limits.MaxEntryBytes || stats == nil || stats.Count != 300 || stats.Min != "23.000000" || stats.Max != "23.000299" || stats.Sum != "6900.04485" || stats.Average != "23.0001495" {
		t.Fatal("unexpected 5-minute results", stats)
	}
	if stats := sample.WindowStats(now); stats.Count != 299 || stats.Min != "23.000001" {
		t.Fatal("incorrect left boundary", stats)
	}
	m.Value.JSON = json.RawMessage("-35.001")
	for range 3 {
		result := v.ApplyMutation(m)
		if result.Err != nil || result.Value.WindowStats(now).Count != 300 {
			t.Fatal("rollover or same-ms sample failed", result.Err)
		}
	}
	for i := range 10 {
		m.Value.JSON = json.RawMessage("1." + strings.Repeat("2", 60))
		if result := v.ApplyMutation(m); result.Err == ErrEntryTooLarge {
			live, _, _ := v.Get("viewer", "business", "temperature")
			if live.Revision != uint64(303+i) || live.WindowStats(now).Count != 300 {
				t.Fatal("byte overflow silently truncated the window")
			}
			return
		} else if result.Err != nil {
			t.Fatal(result.Err)
		}
	}
	t.Fatal("expected byte overflow")
}

func TestVariablesWindowPrecisionAndCompatibility(t *testing.T) {
	now := time.Unix(300, 0)
	v := newTestVariables(t, testVariableLimits(), func() time.Time { return now })
	m := collectionInput(VariableWindowAdd, "temp", "0", 3)
	m.WindowSeconds = 1
	for _, old := range []string{`{"a":1}`, `{"$window":1,"samples":[1,2]}`, `{"$window":1,"capacity":1,"seconds":1,"start_ms":1,"gaps":"","samples":["1"]}`,
		`{"$window":1,"capacity":1,"seconds":1,"start_ms":1,"gaps":"","samples":[1],"other":2}`} {
		value := setTestVariable(t, v, "business", "temp", variableValue(VariableObject, old), time.Minute)
		if value.WindowStats(now) != nil || v.ApplyMutation(m).Err != ErrVariableCollection {
			t.Fatal("ordinary object was treated as a window")
		}
		if read, _, _ := v.Get("viewer", "business", "temp"); string(read.JSON) != old || read.Revision != value.Revision {
			t.Fatal("ordinary object was modified")
		}
	}
	v.Delete("admin", "business", "temp")
	var stats *VariableWindowStats
	for _, input := range []string{"9007199254740993.1", "-9007199254740993", "0.3"} {
		m.Value.JSON = json.RawMessage(input)
		result := v.ApplyMutation(m)
		if result.Err != nil {
			t.Fatal(result.Err)
		}
		stats = result.Value.WindowStats(now)
	}
	if stats.Sum != "0.4" || stats.AverageFraction != "2/15" || stats.Average != "0.133333333333" {
		t.Fatal("inexact decimal or average", stats)
	}
	m.Capacity = 2
	if result := v.ApplyMutation(m); result.Err != ErrVariableCollection {
		t.Fatal("accepted a different window contract")
	}
	m.Capacity = 3
	for _, input := range []string{"1e100", "1e-100", "1." + strings.Repeat("0", 63)} {
		m.Value.JSON = json.RawMessage(input)
		if result := v.ApplyMutation(m); result.Err != ErrVariableCollection {
			t.Fatal("oversized number", result.Err)
		}
	}
}

func TestVariablesWindowFixedPointMatchesRationals(t *testing.T) {
	for _, raw := range []string{
		"-0,0.000000001,-0.000000001,10.015,9.000233,-10.0023",
		strings.Repeat("9999999.999999999,", 299) + "9999999.999999998",
		strings.Repeat("-9999999.999999999,", 299) + "-9999999.999999998",
	} {
		var fast, precise VariableWindowStats
		a, b := fast.fixedPointSum([]byte(raw)), precise.rationalSum([]byte(raw))
		if a == nil || b == nil || a.Cmp(b) != 0 || fast.Min != precise.Min || fast.Max != precise.Max {
			t.Fatal("different decimal sum or extrema", a, b)
		}
	}
	for _, raw := range []string{"1,2,3e0", "1e-99", "10000000", "0.1234567891"} {
		var stats VariableWindowStats
		if stats.fixedPointSum([]byte(raw)) != nil || stats.rationalSum([]byte(raw)) == nil {
			t.Fatal("unbounded decimal entered fixed point path", raw)
		}
	}
}

func BenchmarkVariablesWindow300(b *testing.B) {
	now := time.Unix(1780000000, 0)
	limits := testVariableLimits()
	limits.MaxEntryBytes = 4096
	v := newTestVariables(b, limits, func() time.Time { return now })
	m := collectionInput(VariableWindowAdd, "temperature", "23.253412", 300)
	m.WindowSeconds = 300
	for range 300 {
		if result := v.ApplyMutation(m); result.Err != nil {
			b.Fatal(result.Err)
		}
		now = now.Add(time.Second)
	}
	b.Run("append", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if result := v.ApplyMutation(m); result.Err != nil {
				b.Fatal(result.Err)
			}
			now = now.Add(time.Second)
		}
	})
	b.Run("summary", func(b *testing.B) {
		reading, _, err := v.Get("viewer", m.Namespace, m.Key)
		if err != nil {
			b.Fatal(err)
		}
		at := now.Add(-time.Millisecond)
		b.ReportAllocs()
		for b.Loop() {
			if stats := reading.WindowStats(at); stats == nil || stats.Count != 300 {
				b.Fatal("lost readings")
			}
		}
	})
}
