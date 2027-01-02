package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

func TestWorkflowActionReferenceImmutableRetryAndBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ref := GraphActionReference{Workflow: "library", Node: "write", Action: "set_variable"}
		raw := GraphNode{ID: "apply", Next: "done", ActionRef: &ref}
		if _, err := CompileWorkflowGraph(raw.ID, []GraphNode{raw, {ID: "done", Action: "recording_trigger"}}); err == nil {
			t.Fatal("unresolved reference compiled")
		}
		source := GraphNode{ID: ref.Node, Action: ref.Action, ShareAction: true, Payload: json.RawMessage(`{"key":"fixed"}`), Retries: 2, Next: "elsewhere"}
		bound, err := raw.BindAction(source)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := CompileWorkflowGraph(raw.ID, []GraphNode{bound, {ID: "done", Action: "recording_trigger"}})
		if err != nil {
			t.Fatal(err)
		}
		clear(source.Payload)
		ref.Workflow = "changed"
		attempts := 0
		invoke := func(step GraphNode, data []byte) error {
			if step.ID == "done" {
				return nil
			}
			if step.ID != raw.ID || step.Action != "set_variable" || string(data) != `{"key":"fixed"}` {
				t.Fatal("caller identity, immutable parameters, or verb changed")
			}
			clear(data)
			attempts++
			if attempts < 3 {
				return ErrWorkflowRetry
			}
			return nil
		}
		short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		trace, err := plan.WalkAt(short, []byte("{}"), time.Now(), invoke)
		if !errors.Is(err, context.DeadlineExceeded) || attempts != 1 || len(trace) != 1 || trace[0].ActionSource != "library/write" {
			t.Fatalf("deadline or trace lost: %v %v", err, trace)
		}
		attempts = 0
		trace, err = plan.Walk([]byte("{}"), invoke)
		if err != nil || len(trace) != 2 || trace[0].Attempts != 3 || trace[0].ActionSource != "library/write" || trace[1].ID != "done" || trace[1].ActionSource != "" {
			t.Fatalf("wrong retry or successor: %v %v", err, trace)
		}
	})
}

func BenchmarkWorkflowActionReference(b *testing.B) {
	source := GraphNode{ID: "write", Action: "set_variable", ShareAction: true, Payload: json.RawMessage(`{"key":"sensor","type":"number","value":25}`)}
	ref := GraphActionReference{Workflow: "library", Node: source.ID, Action: source.Action}
	for _, count := range []int{1, WorkflowGraphMaxNodes} {
		for _, shared := range []bool{false, true} {
			b.Run(fmt.Sprintf("steps=%d/shared=%t", count, shared), func(b *testing.B) {
				nodes := make([]GraphNode, count)
				for i := range count {
					n := source
					if shared {
						var err error
						n, err = (GraphNode{ActionRef: &ref}).BindAction(source)
						if err != nil {
							b.Fatal(err)
						}
					}
					n.ID = fmt.Sprint(i)
					if i+1 < count {
						n.Next = fmt.Sprint(i + 1)
					}
					nodes[i] = n
				}
				plan, err := CompileWorkflowGraph("0", nodes)
				if err != nil {
					b.Fatal(err)
				}
				invoke := func(GraphNode, []byte) error { return nil }
				payload := []byte("{}")
				b.ReportAllocs()
				for b.Loop() {
					if trace, err := plan.Walk(payload, invoke); err != nil || len(trace) != count {
						b.Fatal("incomplete walk")
					}
				}
			})
		}
	}
}
