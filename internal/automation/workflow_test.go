package automation

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type workflowClock struct{ now time.Time }

func (c *workflowClock) Now() time.Time { return c.now }

func workflowTestLimits() WorkflowLimits {
	return WorkflowLimits{MaxNodes: 4, MaxHistory: 3, MaxConcurrency: 1, MaxAttempts: 3, MaxPayloadBytes: 64, DedupWindow: time.Minute}
}

func newWorkflowTest(t *testing.T) (*Workflow, *workflowClock) {
	t.Helper()
	clock := &workflowClock{now: time.Unix(100, 0)}
	w, err := NewWorkflow(workflowTestLimits(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	return w, clock
}

func addWorkflowNode(t *testing.T, w *Workflow, node WorkflowNode) {
	t.Helper()
	if err := w.AddNode(node); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowDebounceDedupCooldownAndBoundedHistory(t *testing.T) {
	w, clock := newWorkflowTest(t)
	addWorkflowNode(t, w, WorkflowNode{ID: "notify", Action: "webhook", Timeout: time.Second, Debounce: time.Second, Cooldown: 2 * time.Second})
	var calls atomic.Int32
	execute := func(ctx context.Context, node WorkflowNode, event WorkflowEvent) error {
		calls.Add(1)
		if node.Action != "webhook" || string(event.Payload) != "latest" {
			t.Fatalf("unexpected action event: %+v", event)
		}
		return nil
	}
	first, err := w.Trigger(context.Background(), WorkflowEvent{ID: "e1", NodeID: "notify", Payload: []byte("old")}, execute)
	if err != nil || !first.Pending {
		t.Fatalf("first trigger = %+v, %v", first, err)
	}
	clock.now = clock.now.Add(500 * time.Millisecond)
	second, err := w.Trigger(context.Background(), WorkflowEvent{ID: "e2", NodeID: "notify", Payload: []byte("latest")}, execute)
	if err != nil || !second.Pending {
		t.Fatalf("second trigger = %+v, %v", second, err)
	}
	if got := w.History(); len(got) != 0 {
		t.Fatalf("debounced action entered history early: %+v", got)
	}
	clock.now = clock.now.Add(900 * time.Millisecond)
	if got := w.Advance(context.Background(), clock.now, execute); len(got) != 0 {
		t.Fatalf("debounce fired too early: %+v", got)
	}
	clock.now = clock.now.Add(200 * time.Millisecond)
	results := w.Advance(context.Background(), clock.now, execute)
	if len(results) != 1 || !results[0].Success || calls.Load() != 1 {
		t.Fatalf("debounce result = %+v calls=%d", results, calls.Load())
	}
	if _, err := w.Trigger(context.Background(), WorkflowEvent{ID: "e2", NodeID: "notify", Payload: []byte("duplicate")}, execute); !errors.Is(err, ErrWorkflowDuplicate) {
		t.Fatalf("duplicate error = %v", err)
	}
	clock.now = clock.now.Add(3 * time.Second)
	if _, err := w.Trigger(context.Background(), WorkflowEvent{ID: "e3", NodeID: "notify", Payload: []byte("after")}, execute); err != nil {
		t.Fatalf("cooldown trigger = %v", err)
	}
	if got := len(w.History()); got > workflowTestLimits().MaxHistory {
		t.Fatalf("history exceeded bound: %d", got)
	}
}

func TestWorkflowRetriesTimeoutAndExplicitFailure(t *testing.T) {
	w, _ := newWorkflowTest(t)
	addWorkflowNode(t, w, WorkflowNode{ID: "retry", Action: "local", Timeout: 20 * time.Millisecond, Attempts: 3})
	var attempts atomic.Int32
	result, err := w.Trigger(context.Background(), WorkflowEvent{ID: "retry-1", NodeID: "retry"}, func(ctx context.Context, _ WorkflowNode, _ WorkflowEvent) error {
		attempt := attempts.Add(1)
		if attempt == 2 {
			return nil
		}
		return errors.New("temporary")
	})
	if err != nil || !result.Success || result.Attempts != 2 || attempts.Load() != 2 {
		t.Fatalf("retry result = %+v err=%v attempts=%d", result, err, attempts.Load())
	}
	addWorkflowNode(t, w, WorkflowNode{ID: "always-fail", Action: "local", Timeout: time.Second, Attempts: 2})
	result, err = w.Trigger(context.Background(), WorkflowEvent{ID: "fail-1", NodeID: "always-fail"}, func(context.Context, WorkflowNode, WorkflowEvent) error { return errors.New("broken") })
	if err != nil || result.Success || result.Attempts != 2 || !strings.Contains(result.Error, ErrWorkflowAttempts.Error()) {
		t.Fatalf("failure result = %+v err=%v", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err = w.Trigger(ctx, WorkflowEvent{ID: "cancelled", NodeID: "retry"}, func(context.Context, WorkflowNode, WorkflowEvent) error {
		t.Fatal("executor ran after cancellation")
		return nil
	})
	if err != nil || result.Success || result.Attempts != 0 {
		t.Fatalf("cancelled result = %+v err=%v", result, err)
	}
}

func TestWorkflowContextTimeoutAndConcurrency(t *testing.T) {
	w, _ := newWorkflowTest(t)
	addWorkflowNode(t, w, WorkflowNode{ID: "slow", Action: "slow", Timeout: 10 * time.Millisecond, Attempts: 1})
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	resultCh := make(chan WorkflowExecution, 1)
	go func() {
		result, _ := w.Trigger(context.Background(), WorkflowEvent{ID: "slow-1", NodeID: "slow"}, func(ctx context.Context, _ WorkflowNode, _ WorkflowEvent) error {
			once.Do(func() { close(started) })
			<-release
			return errors.New("released")
		})
		resultCh <- result
	}()
	<-started
	if _, err := w.Trigger(context.Background(), WorkflowEvent{ID: "slow-2", NodeID: "slow"}, func(context.Context, WorkflowNode, WorkflowEvent) error { return nil }); !errors.Is(err, ErrWorkflowConcurrency) {
		t.Fatalf("concurrency error = %v", err)
	}
	close(release)
	result := <-resultCh
	if result.Success || result.Attempts != 1 || !strings.Contains(result.Error, ErrWorkflowAttempts.Error()) {
		t.Fatalf("timeout result = %+v", result)
	}
}
