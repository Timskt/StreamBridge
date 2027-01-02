package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWorkflowMetricsVersionOriginAndTiming(t *testing.T) {
	clock := &workflowClock{now: time.Unix(1700000000, 0)}
	limits := workflowTestLimits()
	limits.MaxHistory = 128
	w, err := NewWorkflow(limits, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	node := WorkflowNode{ID: "graph.sensor", Action: "graph", Timeout: time.Second, Attempts: 1}
	const firstRevision = uint64(9007199254740993)
	var seq int
	trigger := func(origin string, revision uint64, duration int, step WorkflowGraphTrace, failure error) {
		t.Helper()
		seq++
		event := WorkflowEvent{NodeID: node.ID, ID: fmt.Sprintf("private-event-%d", seq), Origin: origin, At: clock.now.Add(-time.Minute)}
		result, err := w.TriggerGraph(t.Context(), event, node, revision, func(context.Context, WorkflowEvent) ([]WorkflowGraphTrace, error) {
			clock.now = clock.now.Add(time.Duration(duration) * time.Microsecond)
			return []WorkflowGraphTrace{step}, failure
		})
		if err != nil || result.ElapsedUS != int64(duration) || result.Success != (failure == nil) {
			t.Fatalf("wrong execution duration or result: %d, %v", result.ElapsedUS, err)
		}
	}
	for n := 100; n > 0; n-- {
		trigger("http", firstRevision, n, WorkflowGraphTrace{Action: "webhook", Outcome: "queued", Attempts: 2, Receipt: "private-receipt"}, nil)
	}
	trigger("mqtt", firstRevision, 0, WorkflowGraphTrace{Action: "script", Outcome: "failed", Issue: "private-issue"}, errors.New("private-error"))
	trigger("http", firstRevision+1, 37, WorkflowGraphTrace{Action: "set_variable", Outcome: "missing_value"}, ErrWorkflowPayload)
	trigger("http", firstRevision+1, 39, WorkflowGraphTrace{Outcome: "failed", Attempts: 3}, context.DeadlineExceeded)
	trigger("http", firstRevision+1, 40, WorkflowGraphTrace{Outcome: "failed"}, context.Canceled)
	m := w.Metrics()
	if len(m.Groups) != 3 || m.Runs != 104 || m.NotRun != 0 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
	updated, original, broker := m.Groups[0], m.Groups[1], m.Groups[2]
	if original.Revision != firstRevision || original.Origin != "http" || original.Timing == nil || *original.Timing != (WorkflowTiming{P50US: 50, P95US: 95, P99US: 99, MaxUS: 100}) || original.Enqueued != 100 || original.Retries != 100 || original.Failed != 0 {
		t.Fatalf("original: %+v %+v", original, original.Timing)
	}
	if updated.Revision != firstRevision+1 || updated.Runs != 3 || updated.Failed != 3 || updated.Retries != 2 || updated.Failures["deadline"] != 1 || updated.Failures["missing_value"] != 1 || updated.Failures["canceled"] != 1 || broker.Origin != "mqtt" || broker.Failures["script"] != 1 || broker.Timing.P95US != 0 {
		t.Fatalf("incorrect attribution %+v, %+v", updated, broker)
	}
	data, err := json.Marshal(m)
	if err != nil || strings.Contains(string(data), "private-") || !strings.Contains(string(data), `"revision":"9007199254740993"`) {
		t.Fatal("exposed event details or lost revision")
	}
}

func TestWorkflowMetricsNotRunAndQueue(t *testing.T) {
	w, clock := newWorkflowTest(t)
	node := WorkflowNode{ID: "graph.sensor", Action: "graph", Attempts: 1, Timeout: time.Second, Debounce: time.Second, Cooldown: 10 * time.Second}
	event := WorkflowEvent{NodeID: node.ID, ID: "early", Origin: "http"}
	exec := func(context.Context, WorkflowEvent) ([]WorkflowGraphTrace, error) {
		clock.now = clock.now.Add(9 * time.Microsecond)
		return nil, nil
	}
	for rev, id := range []string{"early", "next"} {
		event.ID = id
		out, err := w.TriggerGraph(t.Context(), event, node, uint64(rev+1), exec)
		if err != nil || !out.Pending {
			t.Fatal("pending", err)
		}
	}
	metrics := w.Metrics()
	if metrics.Runs != 0 || metrics.NotRun != 1 || metrics.Groups[0].Revision != 1 || metrics.Groups[0].NotRun["superseded"] != 1 || metrics.Groups[0].Timing != nil {
		t.Fatal("wrong pending attribution", metrics)
	}
	clock.now = clock.now.Add(1300 * time.Millisecond)
	w.Advance(t.Context(), clock.now, func(context.Context, WorkflowNode, WorkflowEvent) error { return nil })
	event.ID = "cooldown"
	if _, err := w.TriggerGraph(t.Context(), event, node, 3, exec); !errors.Is(err, ErrWorkflowCooldown) {
		t.Fatal(err)
	}
	metrics = w.Metrics()
	if metrics.Runs != 1 || metrics.NotRun != 2 || metrics.Groups[0].NotRun["cooldown"] != 1 || metrics.Groups[1].Revision != 2 || metrics.Groups[1].Timing.QueueP95US != 1300000 || metrics.Groups[1].Timing.MaxUS != 9 {
		t.Fatal("wrong queue attribution", metrics)
	}
	event.ID = "next"
	for i := range 10 {
		if _, err := w.TriggerGraph(t.Context(), event, node, uint64(i+10), exec); !errors.Is(err, ErrWorkflowDuplicate) {
			t.Fatal(err)
		}
	}
	metrics = w.Metrics()
	if metrics.Limit != 3 || metrics.NotRun != 3 || metrics.Runs != 1 || len(metrics.Groups) != 4 || metrics.Groups[0].Revision != 19 || metrics.Groups[2].Revision != 17 || metrics.Groups[2].NotRun["duplicate"] != 1 || metrics.Groups[3].Runs != 1 {
		t.Fatal("window eviction", metrics)
	}
}

func TestWorkflowMetricsConcurrentAndCapacity(t *testing.T) {
	limits := workflowTestLimits()
	limits.MaxSeenEvents = 1
	w, err := NewWorkflow(limits, nil)
	if err != nil {
		t.Fatal(err)
	}
	addWorkflowNode(t, w, WorkflowNode{ID: "write", Action: "variable", Timeout: time.Second, Attempts: 1})
	active := make(chan struct{})
	finish := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := w.Trigger(t.Context(), WorkflowEvent{ID: "first", NodeID: "write", Origin: "manual"}, func(ctx context.Context, _ WorkflowNode, _ WorkflowEvent) error {
			close(active)
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		done <- err
	}()
	<-active
	event := WorkflowEvent{ID: "next", NodeID: "write", Origin: "manual"}
	exec := func(context.Context, WorkflowNode, WorkflowEvent) error { return nil }
	if _, err = w.Trigger(t.Context(), event, exec); !errors.Is(err, ErrWorkflowConcurrency) {
		t.Fatal(err)
	}
	close(finish)
	w.Metrics()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = w.Trigger(t.Context(), event, exec); !errors.Is(err, ErrWorkflowEventLimit) {
		t.Fatal(err)
	}
	m := w.Metrics()
	if m.Runs != 1 || m.NotRun != 2 || len(m.Groups) != 1 || m.Groups[0].NotRun["concurrency"] != 1 || m.Groups[0].NotRun["capacity"] != 1 {
		t.Fatal(m)
	}
}

func BenchmarkWorkflowMetrics(b *testing.B) {
	for _, groups := range []int{1, 8, 128} {
		b.Run(fmt.Sprintf("groups-%d", groups), func(b *testing.B) {
			limits := workflowTestLimits()
			limits.MaxHistory = 128
			w, err := NewWorkflow(limits, nil)
			if err != nil {
				b.Fatal(err)
			}
			for i := range 128 {
				w.appendHistory(WorkflowExecution{NodeID: "graph.sample", Origin: "http", Revision: uint64(1 + i%groups), ElapsedUS: int64(i), Success: true, Trace: []WorkflowGraphTrace{{Outcome: "queued", Attempts: 2}}})
				w.noteNotRun(WorkflowEvent{NodeID: "graph.sample", Origin: "http"}, uint64(1+i%groups), "cooldown")
			}
			b.ReportAllocs()
			for b.Loop() {
				if len(w.Metrics().Groups) != groups {
					b.Fatal("group count")
				}
			}
		})
	}
}
