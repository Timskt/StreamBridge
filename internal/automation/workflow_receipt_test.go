package automation

import (
	"context"
	"errors"
	"testing"
	"time"
)

func expectWorkflowReceipt(t *testing.T, w *Workflow, event WorkflowEvent, want string) {
	t.Helper()
	reply, err := w.Trigger(t.Context(), event, func(context.Context, WorkflowNode, WorkflowEvent) error {
		t.Fatal("a duplicate reached the executor")
		return nil
	})
	if !errors.Is(err, ErrWorkflowDuplicate) || reply.DuplicateStatus != want || reply.Success || reply.Pending || len(reply.Trace) != 0 {
		t.Fatalf("duplicate receipt %q, want %q, err %v", reply.DuplicateStatus, want, err)
	}
}

func TestWorkflowReceiptDebounceAndCancellation(t *testing.T) {
	w, clock := newWorkflowTest(t)
	node := WorkflowNode{ID: "sensor", Action: "write", Timeout: time.Second, Debounce: time.Second, Attempts: 1}
	addWorkflowNode(t, w, node)
	var calls int
	execute := func(_ context.Context, _ WorkflowNode, event WorkflowEvent) error {
		calls++
		if event.ID != "last" || event.ReceiptScope != "" {
			t.Fatal("executed a discarded event or forwarded caller identity")
		}
		return nil
	}
	queue := func(id string) WorkflowEvent {
		t.Helper()
		event := WorkflowEvent{ID: id, NodeID: node.ID, Origin: "http", ReceiptScope: "integration:source"}
		if result, err := w.Trigger(t.Context(), event, execute); err != nil || !result.Pending {
			t.Fatal("expected pending debounce", err)
		}
		expectWorkflowReceipt(t, w, event, "pending")
		return event
	}
	replaced := queue("replaced")
	canceled := queue("canceled")
	expectWorkflowReceipt(t, w, replaced, "superseded")
	w.CancelPending("")
	expectWorkflowReceipt(t, w, canceled, "canceled")
	removed := queue("removed")
	w.RemoveNode(node.ID)
	addWorkflowNode(t, w, node)
	expectWorkflowReceipt(t, w, removed, "canceled")
	last := queue("last")
	clock.now = clock.now.Add(time.Second)
	w.Advance(t.Context(), clock.now, execute)
	expectWorkflowReceipt(t, w, last, "succeeded")
	if calls != 1 || w.PendingCount() != 0 {
		t.Fatal("unexpected delayed action or retained payload")
	}
}

func TestWorkflowReceiptScopeFailureAndHistoryEviction(t *testing.T) {
	w, _ := newWorkflowTest(t)
	for _, name := range []string{"left", "right"} {
		addWorkflowNode(t, w, WorkflowNode{ID: name, Action: "write", Timeout: time.Second, Attempts: 1})
	}
	original := WorkflowEvent{ID: "sample", NodeID: "left", Origin: "http", ReceiptScope: "integration:sender", Payload: []byte("123")}
	fail := func(context.Context, WorkflowNode, WorkflowEvent) error { return errors.New("action failed") }
	for _, id := range []string{"sample", "one", "two", "three", "four"} {
		event := original
		event.ID = id
		if result, err := w.Trigger(t.Context(), event, fail); err != nil || result.Success {
			t.Fatal("expected failed execution", err)
		}
	}
	if w.History()[0].EventID == original.ID {
		t.Fatal("expected the original history entry to have been evicted")
	}
	expectWorkflowReceipt(t, w, original, "failed")
	other := original
	other.ReceiptScope = "integration:other"
	expectWorkflowReceipt(t, w, other, "conflict")
	other = original
	other.Payload = []byte("124")
	expectWorkflowReceipt(t, w, other, "conflict")
	other = original
	other.NodeID = "right"
	expectWorkflowReceipt(t, w, other, "conflict")
	other = original
	other.Origin = "mqtt"
	expectWorkflowReceipt(t, w, other, "conflict")
	other.ReceiptScope = ""
	expectWorkflowReceipt(t, w, other, "")
	other.ID = "untracked"
	if _, err := w.Trigger(t.Context(), other, fail); err != nil {
		t.Fatal(err)
	}
	original.ID = other.ID
	expectWorkflowReceipt(t, w, original, "conflict")
}

func TestWorkflowReceiptLateCompletionAfterExpiry(t *testing.T) {
	limits := workflowTestLimits()
	limits.MaxConcurrency = 2
	limits.MaxSeenEvents = 1
	w, err := NewWorkflow(limits, nil)
	if err != nil {
		t.Fatal(err)
	}
	addWorkflowNode(t, w, WorkflowNode{ID: "write", Action: "write", Timeout: time.Second, Attempts: 1})
	first := WorkflowEvent{ID: "sample", NodeID: "write", Origin: "http", ReceiptScope: "editor", At: time.Unix(100, 0)}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = w.Trigger(t.Context(), first, func(ctx context.Context, _ WorkflowNode, _ WorkflowEvent) error {
			close(entered)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first execution never started")
	}
	expectWorkflowReceipt(t, w, first, "processing")
	next := first
	next.At = first.At.Add(limits.DedupWindow)
	result, err := w.Trigger(t.Context(), next, func(context.Context, WorkflowNode, WorkflowEvent) error {
		return errors.New("new attempt failed")
	})
	close(release)
	<-done
	if err != nil || result.Success || len(w.seen) != 1 {
		t.Fatal("expired receipt still occupied the event limit", err)
	}
	expectWorkflowReceipt(t, w, next, "failed")
}

func BenchmarkWorkflowReceipt(b *testing.B) {
	for _, tc := range []struct {
		name      string
		scope     string
		duplicate bool
	}{{"untracked", "", false}, {"tracked", "integration:source", false}, {"redelivery", "integration:source", true}} {
		b.Run(tc.name, func(b *testing.B) {
			limits := workflowTestLimits()
			limits.MaxPayloadBytes = 16 << 10
			w, err := NewWorkflow(limits, nil)
			if err != nil {
				b.Fatal(err)
			}
			if err := w.AddNode(WorkflowNode{ID: "activity", Action: "write", Timeout: time.Second, Attempts: 1}); err != nil {
				b.Fatal(err)
			}
			event := WorkflowEvent{ID: "item", NodeID: "activity", Payload: make([]byte, 1024), Origin: "http", ReceiptScope: tc.scope, At: time.Unix(100, 0)}
			execute := func(context.Context, WorkflowNode, WorkflowEvent) error { return nil }
			if _, err := w.Trigger(b.Context(), event, execute); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if !tc.duplicate {
					event.At = event.At.Add(limits.DedupWindow)
				}
				result, err := w.Trigger(b.Context(), event, execute)
				if tc.duplicate {
					if !errors.Is(err, ErrWorkflowDuplicate) || result.DuplicateStatus != "succeeded" {
						b.Fatal("unexpected duplicate status", err)
					}
				} else if err != nil || !result.Success {
					b.Fatal("execution failed", err)
				}
			}
		})
	}
}
