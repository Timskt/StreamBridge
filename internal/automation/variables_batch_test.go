package automation

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestVariablesBatchOrderQuotasAndRecovery(t *testing.T) {
	now := time.Unix(1000, 0)
	limits := testVariableLimits()
	limits.MaxEntries = 2
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 5, 512, time.Minute
	var disk VariableSnapshot
	commits := 0
	start := func() *Variables {
		t.Helper()
		v := newTestVariables(t, limits, func() time.Time { return now })
		if err := v.EnablePersistence("admin", disk, func(snapshot VariableSnapshot) error {
			commits++
			disk = snapshot
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := start()
	if err := v.SetHistoryPersistence("admin", "business", true); err != nil {
		t.Fatal(err)
	}
	counter := VariableMutation{Operation: VariableChangeIncrement, Principal: "admin", Namespace: "business", Key: "count", Delta: 1, TTL: time.Minute}
	cas := counter
	cas.Operation, cas.Delta, cas.ExpectedRevision = VariableChangeCAS, 0, 1
	cas.Value = variableValue(VariableNumber, "9007199254740993")
	denied := counter
	denied.Principal = "viewer"
	overflow := counter
	overflow.Delta = math.MaxInt64
	camera := counter
	camera.Namespace = "camera"
	extra := counter
	extra.Key = "extra"
	remove := counter
	remove.Operation = VariableChangeDelete
	replace := counter
	replace.Operation = VariableChangeSet
	replace.Value = variableValue(VariableBool, "true")
	results := v.ApplyPersistentBatch([]VariableMutation{counter, cas, cas, denied, overflow, counter, camera, extra, replace, remove, remove, replace})
	if commits != 2 || disk.Revision != 6 || len(disk.Values) != 2 {
		t.Fatal("expected one opt-in and one batch snapshot", commits, disk.Revision)
	}
	for i, expected := range []uint64{1, 2, 0, 0, 0, 3, 4, 0, 0, 0, 0, 6} {
		if results[i].Value.Revision != expected || results[i].Applied != (expected != 0 || i == 9) {
			t.Fatalf("operation %d got revision %d, applied %v", i, results[i].Value.Revision, results[i].Applied)
		}
	}
	for index, want := range map[int]error{2: nil, 3: ErrVariablePermission, 4: ErrVariableOverflow, 7: ErrEntryLimit, 8: ErrVariableType, 10: nil} {
		if results[index].Err != want {
			t.Fatalf("operation %d got %v, want %v", index, results[index].Err, want)
		}
	}
	results[5].Value.JSON[0] = '0'
	results[11].Value.JSON[0] = 'x'
	if len(disk.History) != 4 || disk.History[0].Revision != 2 || string(disk.History[1].Value.JSON) != "9007199254740994" || disk.History[2].Operation != VariableChangeDelete || string(disk.History[3].Value.JSON) != "true" {
		t.Fatal("wrong history, lost precision or snapshot aliases mutable results")
	}
	page, err := v.ObserveHistory("viewer", "business", 0, "", false)
	if err != nil || !page.Persistent || page.Latest != 5 || page.Pruned != 1 || !page.Gap || string(page.Changes[3].Value.JSON) != "true" {
		t.Fatal("wrong batch observer state", err)
	}
	v.ApplyPersistentBatch([]VariableMutation{cas, denied})
	if commits != 2 {
		t.Fatal("unsuccessful changes unnecessarily synced")
	}
	v = start()
	if page, _ := v.ObserveHistory("device", "camera", 0, "", false); page.Persistent || len(page.Changes) != 0 {
		t.Fatal("unexpected camera history after restore")
	}
	if live, found, err := v.Get("viewer", "business", "count"); err != nil || !found || live.Revision != 6 || string(live.JSON) != "true" {
		t.Fatal("restore lost final value", err)
	}
	now = now.Add(time.Minute)
	results = v.ApplyPersistentBatch([]VariableMutation{remove, counter, extra})
	if results[0].Applied || results[1].Value.Revision != 7 || string(results[1].Value.JSON) != "1" || results[2].Value.Revision != 8 || len(disk.History) != 3 || disk.History[0].Operation != VariableChangeExpire {
		t.Fatal("batch did not expire old values, reclaim capacity and start from zero")
	}
	now = now.Add(time.Minute)
	if _, found, err := v.Get("viewer", "business", "count"); err != nil || found {
		t.Fatal("adopted store uses an obsolete clock", err)
	}
}

func TestVariablesBatchVisibilityAndFailedCommit(t *testing.T) {
	limits := testVariableLimits()
	limits.HistoryEntries, limits.HistoryBytes, limits.HistoryTTL = 4, 512, time.Minute
	store := newTestVariables(t, limits, nil)
	entered, release := make(chan struct{}, 1), make(chan error)
	if err := store.EnablePersistence("admin", VariableSnapshot{}, func(snapshot VariableSnapshot) error {
		if snapshot.Revision == 1 {
			return nil
		}
		entered <- struct{}{}
		return <-release
	}); err != nil {
		t.Fatal(err)
	}
	setTestVariable(t, store, "business", "count", variableValue(VariableNumber, "8"), time.Minute)
	page, _ := store.ObserveHistory("viewer", "business", 1, "", true)
	camera, _ := store.ObserveHistory("device", "camera", 0, "", true)
	commands := []VariableMutation{
		{Operation: VariableChangeIncrement, Principal: "admin", Namespace: "business", Key: "count", Delta: 1, TTL: time.Minute},
		{Operation: VariableChangeCAS, Principal: "admin", Namespace: "business", Key: "count", ExpectedRevision: 2, Value: variableValue(VariableNumber, "20"), TTL: time.Minute},
	}
	failed := errors.New("snapshot unavailable")
	for _, failure := range []error{failed, nil} {
		done := make(chan []VariableMutationResult, 1)
		go func() { done <- store.ApplyPersistentBatch(commands) }()
		<-entered
		if store.mu.TryLock() {
			store.mu.Unlock()
			t.Fatal("readers could enter the staged commit")
		}
		read := make(chan Variable, 1)
		go func() {
			value, _, _ := store.Get("viewer", "business", "count")
			read <- value
		}()
		select {
		case <-page.Wake:
			t.Fatal("uncommitted changes woke observers")
		default:
		}
		release <- failure
		results, live := <-done, <-read
		changes, _ := store.ObserveHistory("viewer", "business", 1, page.Epoch, false)
		if failure != nil {
			for _, result := range results {
				if result.Err != failed || result.Applied || result.Value.JSON != nil || result.Value.Revision != 0 {
					t.Fatal("failed batch exposed staged results")
				}
			}
			if live.Revision != 1 || string(live.JSON) != "8" || changes.Latest != 1 || len(changes.Changes) != 0 || changes.Reset {
				t.Fatal("failed commit changed the reader state or epoch")
			}
			continue
		}
		if !results[0].Applied || !results[1].Applied || live.Revision != 3 || string(live.JSON) != "20" || changes.Reset || len(changes.Changes) != 2 {
			t.Fatal("retry lost chained CAS or read an intermediate value")
		}
	}
	select {
	case <-page.Wake:
	default:
		t.Fatal("committed batch did not wake observers")
	}
	select {
	case <-camera.Wake:
		t.Fatal("unrelated namespace woke up")
	default:
	}
}
