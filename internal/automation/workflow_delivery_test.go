package automation

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func workflowDeliveryTest(t *testing.T, records []WorkflowDelivery, commit func([]WorkflowDelivery) error) (*Workflow, WorkflowEvent) {
	t.Helper()
	w, err := NewWorkflow(workflowTestLimits(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.CloseDeliveries)
	addWorkflowNode(t, w, WorkflowNode{ID: "sensor", Action: "write", Timeout: time.Second, Attempts: 1})
	if err := w.EnableDeliveries(records, commit, nil); err != nil {
		t.Fatal(err)
	}
	return w, WorkflowEvent{ID: "sample", NodeID: "sensor", Origin: "http", ReceiptScope: "integration:sender", PersistReceipt: true}
}

func TestWorkflowScopedEventsDoNotCollideWithGlobalReceipts(t *testing.T) {
	var disk []WorkflowDelivery
	w, global := workflowDeliveryTest(t, nil, func(next []WorkflowDelivery) error {
		disk = slices.Clone(next)
		return nil
	})
	calls := 0
	run := func(context.Context, WorkflowNode, WorkflowEvent) error {
		calls++
		return nil
	}
	local := WorkflowEvent{NodeID: global.NodeID, ID: global.ID, Origin: "mqtt"}
	if _, err := w.TriggerScoped(t.Context(), "a", global, run); !errors.Is(err, ErrWorkflowNode) {
		t.Fatal("scoped delivery must stay in memory")
	}
	if _, err := w.TriggerScoped(t.Context(), "", local, run); !errors.Is(err, ErrWorkflowNode) {
		t.Fatal("empty scope must not enter the global table")
	}
	if got, err := w.TriggerScoped(t.Context(), "a", local, run); err != nil || got.EventID != local.ID || len(disk) != 0 {
		t.Fatal("scoped action changed the event identity or persisted it", err)
	}
	if _, err := w.Trigger(t.Context(), global, run); err != nil || len(disk) != 1 || disk[0].Status != "succeeded" {
		t.Fatal("local action blocked a global receipt", err)
	}
	if _, err := w.TriggerScoped(t.Context(), "b", local, run); err != nil {
		t.Fatal("global receipt blocked an independent reader", err)
	}
	if _, err := w.TriggerScoped(t.Context(), "a", local, run); !errors.Is(err, ErrWorkflowDuplicate) {
		t.Fatal("scoped duplicate was admitted", err)
	}
	if got, err := w.Trigger(t.Context(), global, run); !errors.Is(err, ErrWorkflowDuplicate) || got.DuplicateStatus != "succeeded" || calls != 3 {
		t.Fatal("global deduplication was changed by direct input", err)
	}
}

func TestWorkflowScopedDeadlinesAcrossRestoreAndRefusal(t *testing.T) {
	w, clock := newWorkflowTest(t)
	t.Cleanup(w.CloseDeliveries)
	addWorkflowNode(t, w, WorkflowNode{ID: "input", Action: "write", Timeout: time.Second, Attempts: 1})
	run := func(context.Context, WorkflowNode, WorkflowEvent) error { return nil }
	event := WorkflowEvent{ID: "ordinary", NodeID: "input"}
	if _, err := w.Trigger(t.Context(), event, run); err != nil {
		t.Fatal(err)
	}
	event.At = clock.now.Add(-45 * time.Second)
	if _, err := w.TriggerScoped(t.Context(), "local", event, run); err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256([]byte("past"))
	records := []WorkflowDelivery{{Key: key, Status: "failed", Expires: clock.now.Add(10 * time.Second)}}
	if err := w.EnableDeliveries(records, func([]WorkflowDelivery) error { return ErrWorkflowReceipt }, nil); err != nil {
		t.Fatal(err)
	}
	invalid := WorkflowEvent{ID: "disk", NodeID: "input", ReceiptScope: "editor", PersistReceipt: true}
	for range 32 {
		if _, err := w.Trigger(t.Context(), invalid, run); !errors.Is(err, ErrWorkflowReceipt) {
			t.Fatal(err)
		}
	}
	if len(w.seen) != 3 || len(w.expiring) != 3 || len(w.deliveries.entries) != 1 {
		t.Fatal("failed commits leaked expiry records")
	}
	clock.now = clock.now.Add(10 * time.Second)
	if got := w.Metrics().Dedup; got.Retained != 2 || got.Scoped != 1 || len(w.deliveries.entries) != 0 {
		t.Fatal("restored deadline behind newer entries", got)
	}
	clock.now = clock.now.Add(5 * time.Second)
	if got := w.Metrics().Dedup; got.Retained != 1 || got.Scoped != 0 {
		t.Fatal("out-of-order input was not released", got)
	}
}

func TestWorkflowDeliveryInterruptionAndWriteFailure(t *testing.T) {
	for _, phase := range []string{"before admission", "after action", "process interruption"} {
		t.Run(phase, func(t *testing.T) {
			var records []WorkflowDelivery
			var writes, calls int
			w, event := workflowDeliveryTest(t, nil, func(next []WorkflowDelivery) error {
				writes++
				if phase == "before admission" && writes == 1 || phase == "after action" && writes == 2 {
					return errors.New("disk write refused")
				}
				records = slices.Clone(next)
				return nil
			})
			run := func(context.Context, WorkflowNode, WorkflowEvent) error {
				calls++
				if len(records) != 1 || records[0].Status != "uncertain" {
					t.Fatal("action started before a durable marker")
				}
				if phase == "process interruption" {
					w.CloseDeliveries()
				}
				return nil
			}
			if _, err := w.Trigger(t.Context(), event, run); !errors.Is(err, ErrWorkflowReceipt) {
				t.Fatal("missing receipt failure", err)
			}
			if phase == "before admission" {
				if calls != 0 || len(records) != 0 || !w.DeliveryStats().Failed {
					t.Fatal("write failure before admission did not prevent execution")
				}
				if result, err := w.Trigger(t.Context(), event, run); err != nil || !result.Success || calls != 1 || w.DeliveryStats().Failed {
					t.Fatal("same ID could not recover after the disk became available", err)
				}
				return
			}
			if calls != 1 || records[0].Status != "uncertain" || w.DeliveryStats().Uncertain != 1 {
				t.Fatal("the interruption did not leave a conservative marker")
			}
			restarted, event := workflowDeliveryTest(t, records, func([]WorkflowDelivery) error { return nil })
			expectWorkflowReceipt(t, restarted, event, "uncertain")
		})
	}
}

func TestWorkflowDeliveryDebounceRestartAndCancellation(t *testing.T) {
	var records []WorkflowDelivery
	w, event := workflowDeliveryTest(t, nil, func(next []WorkflowDelivery) error {
		records = slices.Clone(next)
		return nil
	})
	addWorkflowNode(t, w, WorkflowNode{ID: event.NodeID, Action: "write", Timeout: time.Second, Debounce: time.Second})
	run := func(context.Context, WorkflowNode, WorkflowEvent) error {
		t.Fatal("discarded debounce event reached the executor")
		return nil
	}
	first := event
	first.ID = "first"
	for _, item := range []WorkflowEvent{first, event} {
		if result, err := w.Trigger(t.Context(), item, run); err != nil || !result.Pending {
			t.Fatal("event was not queued", err)
		}
	}
	expectWorkflowReceipt(t, w, event, "pending")
	crash, _ := workflowDeliveryTest(t, records, func([]WorkflowDelivery) error { return nil })
	expectWorkflowReceipt(t, crash, first, "superseded")
	expectWorkflowReceipt(t, crash, event, "uncertain")
	w.CancelPending("")
	graceful, _ := workflowDeliveryTest(t, records, func([]WorkflowDelivery) error { return nil })
	expectWorkflowReceipt(t, graceful, first, "superseded")
	expectWorkflowReceipt(t, graceful, event, "canceled")
}

func TestWorkflowDeliveryBoundAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deadline := time.Now().Add(time.Minute)
		records := make([]WorkflowDelivery, WorkflowDeliveryLimit)
		for i := range records {
			records[i] = WorkflowDelivery{Key: sha256.Sum256([]byte(strconv.Itoa(i))), Expires: deadline, Status: "succeeded"}
		}
		var writes atomic.Int32
		w, event := workflowDeliveryTest(t, records, func(next []WorkflowDelivery) error {
			if writes.Add(1) == 1 && len(next) > 0 {
				t.Error("did not reclaim expired receipts together")
			}
			return nil
		})
		run := func(context.Context, WorkflowNode, WorkflowEvent) error { return nil }
		if _, err := w.Trigger(t.Context(), event, run); !errors.Is(err, ErrWorkflowEventLimit) || writes.Load() != 0 {
			t.Fatal("full store accepted a new event or attempted a write", err)
		}
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if writes.Load() != 1 || w.DeliveryStats().Retained != 0 {
			t.Fatal("idle timer did not erase expired receipts")
		}
		if result, err := w.Trigger(t.Context(), event, run); err != nil || !result.Success || writes.Load() != 3 {
			t.Fatal("expired receipts still consume the limit", err)
		}
		if !w.SetDeliveryDraining(true) {
			t.Fatal("draining discarded an unexpired receipt")
		}
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if writes.Load() != 4 || w.SetDeliveryDraining(true) {
			t.Fatal("drained store did not release at expiry")
		}
		w.CloseDeliveries()
	})
}

func TestWorkflowDeliveryCanceledDuringReservation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var records []WorkflowDelivery
	w, event := workflowDeliveryTest(t, nil, func(next []WorkflowDelivery) error {
		records = slices.Clone(next)
		cancel()
		return nil
	})
	addWorkflowNode(t, w, WorkflowNode{ID: event.NodeID, Action: "write", Timeout: time.Second, Debounce: time.Second})
	if result, err := w.Trigger(ctx, event, func(context.Context, WorkflowNode, WorkflowEvent) error {
		t.Fatal("canceled inbound event executed")
		return nil
	}); !errors.Is(err, ErrWorkflowReceipt) || result.Pending || w.PendingCount() != 0 {
		t.Fatal("canceled reservation admitted an action", err)
	}
	if len(records) != 1 || records[0].Status != "canceled" {
		t.Fatal("canceled event did not leave a final receipt")
	}
}

func TestWorkflowDeliveryCleanupRetryAndRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var writes, releases atomic.Int32
		w, err := NewWorkflow(workflowTestLimits(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer w.CloseDeliveries()
		records := []WorkflowDelivery{{Expires: time.Now().Add(time.Second), Status: "succeeded"}}
		err = w.EnableDeliveries(records, func(next []WorkflowDelivery) error {
			if writes.Add(1) == 1 {
				return errors.New("temporary disk error")
			}
			return nil
		}, func() { releases.Add(1) })
		if err != nil || !w.SetDeliveryDraining(true) {
			t.Fatal("could not start draining")
		}
		time.Sleep(time.Second + deliveryExpiryBatch)
		synctest.Wait()
		if stats := w.DeliveryStats(); !stats.Failed || stats.Retained != 0 || releases.Load() != 0 {
			t.Fatal("failed cleanup hid the error or released the lock early")
		}
		time.Sleep(deliveryCleanupRetry)
		synctest.Wait()
		if stats := w.DeliveryStats(); stats.Failed || writes.Load() != 2 || releases.Load() != 1 {
			t.Fatal("cleanup retry did not release the drained lock")
		}
	})
}

func TestWorkflowDeliveryConcurrentDuplicateAndMissingScope(t *testing.T) {
	w, event := workflowDeliveryTest(t, nil, func([]WorkflowDelivery) error { return nil })
	other := event
	other.ReceiptScope = ""
	if _, err := w.Trigger(t.Context(), other, func(context.Context, WorkflowNode, WorkflowEvent) error {
		t.Fatal("accepted persistence without an authenticated scope")
		return nil
	}); !errors.Is(err, ErrWorkflowReceipt) {
		t.Fatal("missing scope was not rejected before execution", err)
	}
	started, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := w.Trigger(t.Context(), event, func(ctx context.Context, _ WorkflowNode, _ WorkflowEvent) error {
			close(started)
			select {
			case <-resume:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatal("first action failed to start", err)
	}
	expectWorkflowReceipt(t, w, event, "processing")
	other = event
	other.PersistReceipt = false
	other.ReceiptScope = "integration:other"
	expectWorkflowReceipt(t, w, other, "conflict")
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	expectWorkflowReceipt(t, w, event, "succeeded")
}

func TestWorkflowDeliveryInvalidRestoreLeavesMemoryUsable(t *testing.T) {
	w, clock := newWorkflowTest(t)
	deadline := clock.now.Add(w.limits.DedupWindow)
	valid := WorkflowDelivery{Expires: deadline, Status: "succeeded"}
	for _, records := range [][]WorkflowDelivery{
		{valid, valid},
		{{Expires: deadline, Status: "pending"}},
		{{Expires: deadline.Add(time.Second), Status: "succeeded"}},
	} {
		if err := w.EnableDeliveries(records, func([]WorkflowDelivery) error { return nil }, nil); !errors.Is(err, ErrWorkflowReceipt) {
			t.Fatal("invalid restore accepted", err)
		}
		if len(w.seen) != 0 || w.deliveries != nil {
			t.Fatal("failed restore left partially admitted receipts")
		}
	}
}
