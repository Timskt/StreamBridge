package automation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkflowGraphSampleValuesBudgetAndOwnership(t *testing.T) {
	graph, err := CompileWorkflowGraph("wide", []GraphNode{
		{ID: "wide", Action: "validate", Next: "duplicate"},
		{ID: "duplicate", Action: "validate", Next: "small"},
		{ID: "small", Action: "validate", Payload: json.RawMessage(`{"ok":true}`), Next: "check-null"},
		{ID: "check-null", When: &GraphCondition{Path: "/nullable", Operator: "exists"}, Next: "check-missing"},
		{ID: "check-missing", When: &GraphCondition{Path: "/absent", Operator: "exists"}, Else: "end"},
		{ID: "end", Action: "validate", Payload: json.RawMessage(`{}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"text":"` + strings.Repeat("x", 12<<10) + `","nullable":null}`
	sample := []byte(want)
	trace, steps, err := graph.InspectSample(t.Context(), sample, time.Now(), func(_ GraphNode, payload []byte) error {
		clear(payload) // A validator cannot mutate what subsequent steps read.
		return nil
	}, nil)
	if err != nil || len(steps) != 6 || len(trace) != 6 {
		t.Fatalf("path = %+v, error = %v", trace, err)
	}
	clear(sample) // The inspection is independent of the caller's buffer.
	if string(steps[0].Value) != want || !steps[1].Omitted || len(steps[1].Value) != 0 || string(steps[2].Value) != `{"ok":true}` || string(steps[3].Value) != "null" || steps[4].Value != nil || steps[4].Omitted || steps[4].Next != "end" || trace[4].Outcome != "unmatched" {
		t.Fatal("invalid inspection values or value budget")
	}
	var total int
	for _, step := range steps {
		total += len(step.Value)
	}
	if total > workflowGraphEventLimit {
		t.Fatalf("retained %d sample bytes", total)
	}
}

func TestWorkflowGraphConditionsAndVariableMapping(t *testing.T) {
	nodes := []GraphNode{
		{ID: "check", When: &GraphCondition{Path: "/sensor/0/a~1b", Operator: "gte", Value: json.RawMessage("9007199254740993")}, Next: "write", Else: "missing"},
		{ID: "write", Action: "set_variable", Payload: json.RawMessage("{\"key\":\"current\"}"), ValuePath: "/sensor/0/a~1b"},
		{ID: "missing", When: &GraphCondition{Path: "/missing", Operator: "missing"}, Next: "observe"},
		{ID: "observe", Action: "observe"},
	}
	graph, err := CompileWorkflowGraph("check", nodes)
	if err != nil {
		t.Fatal(err)
	}
	nodes[0].When.Operator = "missing"
	nodes[1].Payload[0] = '['
	for _, tc := range []struct {
		payload            string
		path, action, data string
	}{
		{"{\"sensor\":[{\"a/b\":9007199254740993}]}", "matched", "set_variable", "{\"key\":\"current\",\"value\":9007199254740993}"},
		{"{\"sensor\":[{\"a/b\":9007199254740992}]}", "unmatched", "observe", "{\"sensor\":[{\"a/b\":9007199254740992}]}"},
		{"{\"sensor\":[{\"a/b\":1e9999999}]}", "unmatched", "observe", "{\"sensor\":[{\"a/b\":1e9999999}]}"},
	} {
		trace, err := graph.Walk([]byte(tc.payload), func(node GraphNode, data []byte) error {
			if node.Action != tc.action || string(data) != tc.data {
				t.Fatalf("unexpected immutable step: %v %q", node, data)
			}
			data[0] = '['
			return nil
		})
		if err != nil || len(trace) < 2 || trace[0].Outcome != tc.path || trace[len(trace)-1].Outcome != "completed" {
			t.Fatalf("trace=%+v err=%v", trace, err)
		}
	}
}

func TestWorkflowGraphRejectsInvalidTopologyAndExpressions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		nodes []GraphNode
	}{
		{"cycle", []GraphNode{{ID: "a", Action: "x", Next: "b"}, {ID: "b", Action: "x", Next: "a"}}},
		{"orphan", []GraphNode{{ID: "a", Action: "x"}, {ID: "b", Action: "x"}}},
		{"duplicate", []GraphNode{{ID: "a", Action: "x"}, {ID: "a", Action: "x"}}},
		{"broken edge", []GraphNode{{ID: "a", Action: "x", Next: "b"}}},
		{"condition without branch", []GraphNode{{ID: "a", When: &GraphCondition{Operator: "exists"}}}},
		{"unsafe syntax", []GraphNode{{ID: "a", When: &GraphCondition{Path: "/temp/~2", Operator: "exists"}, Next: "b"}, {ID: "b", Action: "x"}}},
		{"non-numeric ordered operand", []GraphNode{{ID: "a", When: &GraphCondition{Path: "/temp", Operator: "gte", Value: json.RawMessage("false")}, Next: "b"}, {ID: "b", Action: "x"}}},
		{"action fields must be an object", []GraphNode{{ID: "a", Action: "x", Payload: json.RawMessage("null")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CompileWorkflowGraph("a", tc.nodes); !errors.Is(err, ErrWorkflowGraph) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestWorkflowGraphAdmissionBoundsAndTraceOwnership(t *testing.T) {
	clock := &workflowClock{now: time.Unix(10, 0)}
	limits := workflowTestLimits()
	limits.MaxSeenEvents = 2
	runner, err := NewWorkflow(limits, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	node := WorkflowNode{ID: "graph.x", Action: "graph", Timeout: time.Second, Attempts: 1}
	trace := []WorkflowGraphTrace{{ID: "check", Outcome: "matched"}}
	execute := func(context.Context, WorkflowEvent) ([]WorkflowGraphTrace, error) { return trace, nil }
	first, err := runner.TriggerGraph(context.Background(), WorkflowEvent{ID: "one", NodeID: node.ID}, node, 3, execute)
	if err != nil || first.Revision != 3 || !first.Success || !slices.Equal(first.Trace, trace) {
		t.Fatalf("bad execution %+v %v", first, err)
	}
	first.Trace[0].Outcome = "changed"
	copy := runner.History()
	copy[0].Trace[0].Outcome = "also changed"
	if got := runner.History()[0].Trace[0].Outcome; got != "matched" {
		t.Fatalf("trace escaped ownership: %s", got)
	}
	if _, err := runner.TriggerGraph(context.Background(), WorkflowEvent{ID: "two", NodeID: node.ID}, node, 3, execute); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.TriggerGraph(context.Background(), WorkflowEvent{ID: "three", NodeID: node.ID}, node, 3, execute); !errors.Is(err, ErrWorkflowEventLimit) {
		t.Fatalf("capacity err=%v", err)
	}
	clock.now = clock.now.Add(time.Minute)
	if _, err := runner.TriggerGraph(context.Background(), WorkflowEvent{ID: "three", NodeID: node.ID}, node, 3, execute); err != nil {
		t.Fatal(err)
	}
}
