package automation

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWorkflowPendingGraphAdmissionAndCancellation(t *testing.T) {
	clock := &workflowClock{now: time.Unix(100, 0)}
	limits := workflowTestLimits()
	limits.MaxNodes = 1
	runner, err := NewWorkflow(limits, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	node := WorkflowNode{ID: "graph.test", Action: "graph", Timeout: time.Second, Debounce: time.Second, Attempts: 1}
	var calls int
	execute := func(_ context.Context, event WorkflowEvent) ([]WorkflowGraphTrace, error) {
		calls++
		if event.ID != "second" || string(event.Payload) != "original" {
			t.Fatalf("delayed action used stale data or shared input")
		}
		return []WorkflowGraphTrace{{ID: "write", Outcome: "completed"}}, nil
	}
	push := func(id string, node WorkflowNode, revision uint64) error {
		payload := []byte("original")
		result, err := runner.TriggerGraph(t.Context(), WorkflowEvent{ID: id, NodeID: node.ID, Origin: "http", Payload: payload}, node, revision, execute)
		clear(payload)
		if err == nil && (!result.Pending || result.Revision != revision) {
			t.Fatalf("unexpected reply %+v", result)
		}
		return err
	}
	if err := push("first", node, 1); err != nil {
		t.Fatal(err)
	}
	clock.now = clock.now.Add(500 * time.Millisecond)
	if err := push("second", node, 2); err != nil {
		t.Fatal(err)
	}
	other := node
	other.ID = "graph.other"
	if err := push("overflow", other, 3); !errors.Is(err, ErrWorkflowEventLimit) {
		t.Fatal(err)
	}
	if err := push("first", node, 1); !errors.Is(err, ErrWorkflowDuplicate) {
		t.Fatal(err)
	}
	if runner.PendingCount() != 1 || runner.NextPending() != clock.now.Add(time.Second) {
		t.Fatal("delayed event wasn't replaced")
	}
	advance := func() []WorkflowExecution {
		return runner.Advance(t.Context(), clock.now, func(context.Context, WorkflowNode, WorkflowEvent) error { t.Fatal("used wrong executor"); return nil })
	}
	clock.now = clock.now.Add(500 * time.Millisecond)
	if len(advance()) != 0 {
		t.Fatal("early execution")
	}
	clock.now = clock.now.Add(500 * time.Millisecond)
	result := advance()
	if calls != 1 || len(result) != 1 || len(result[0].Trace) != 1 || result[0].Origin != "http" || result[0].Revision != 2 || result[0].Started.Sub(result[0].Received) != time.Second {
		t.Fatalf("execution lost original metadata: %+v", result)
	}
	if err := push("third", node, 2); err != nil {
		t.Fatal(err)
	}
	runner.CancelPending(node.ID)
	clock.now = clock.now.Add(time.Second)
	if !runner.NextPending().IsZero() || len(advance()) > 0 {
		t.Fatal("cancelled action was retained")
	}
	if err := push("third", node, 2); !errors.Is(err, ErrWorkflowDuplicate) {
		t.Fatal(err)
	}
}

func TestWorkflowGraphRetryIsLocalBoundedAndCancellable(t *testing.T) {
	graph, err := CompileWorkflowGraph("a", []GraphNode{{ID: "a", Action: "write", Next: "b"}, {ID: "b", Action: "write", Retries: 2}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		count   int
		failure error
		cancel  bool
		recover bool
	}{
		{"recovered", 2, ErrWorkflowRetry, false, true}, {"bounded", 3, ErrWorkflowRetry, false, false},
		{"permanent", 1, ErrWorkflowNode, false, false}, {"cancelled", 1, ErrWorkflowRetry, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := map[string]int{}
			trace, err := graph.WalkAt(ctx, []byte("{}"), time.Now(), func(node GraphNode, payload []byte) error {
				if string(payload) != "{}" {
					t.Fatal("mutated payload was reused")
				}
				clear(payload)
				seen[node.ID]++
				if node.ID == "a" || test.recover && seen[node.ID] == 2 {
					return nil
				}
				if test.cancel {
					cancel()
				}
				return test.failure
			})
			if (err == nil) != test.recover || test.cancel && !errors.Is(err, context.Canceled) || len(trace) != 2 || trace[1].Attempts != test.count || seen["a"] != 1 || seen["b"] != test.count {
				t.Fatalf("unexpected retry trace: %+v %v", trace, err)
			}
		})
	}
	for _, bad := range []GraphNode{{ID: "a", Action: "write", Retries: 3}, {ID: "a", Script: "x = 1", Retries: 1}, {ID: "a", Action: "write", Retries: -1}} {
		if _, err := CompileWorkflowGraph(bad.ID, []GraphNode{bad}); err == nil {
			t.Fatalf("invalid retry declaration accepted: %+v", bad)
		}
	}
}
