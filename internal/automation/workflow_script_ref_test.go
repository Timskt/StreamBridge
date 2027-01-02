package automation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWorkflowScriptReferenceCompiledProjectionAndLimits(t *testing.T) {
	ref := GraphScriptReference{Workflow: "library", Node: "calc"}
	source := `number = read("/n") * 2`
	c := WorkflowGraphCompiler{ResolveScript: func(request GraphScriptReference) (string, bool) {
		return source, request == ref
	}}
	node := GraphNode{ID: "run", ScriptRef: &ref, Next: "after"}
	after := GraphNode{ID: "after", Script: source}
	graph, err := c.Compile("run", []GraphNode{node, after})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := graph.steps["run"].script, graph.steps["after"].script; &a[0] != &b[0] {
		t.Fatal("identical source programs not reused")
	}
	// An already compiled graph does not touch the resolver after publication.
	source = `number = read("/updated")`
	trace, samples, err := graph.InspectSample(t.Context(), []byte(`{"n":3}`), time.Now(), unusedScriptAction, nil)
	if err == nil || len(trace) != 2 || len(samples) != 2 || string(samples[0].Value) != `{"number":6}` || trace[1].Line != 1 {
		t.Fatalf("published execution: %+v %+v %v", trace, samples, err)
	}
	result, trace, err := c.DebugNode(context.Background(), node, []byte(`{"updated":7}`), time.Now(), unusedScriptAction, false)
	if err != nil || len(trace) != 1 || result.Next != "after" || string(result.Output) != `{"number":7}` {
		t.Fatalf("updated single-step debug: %+v %+v %v", result, trace, err)
	}
	node.Next = ""
	if _, err = CompileWorkflowGraph(node.ID, []GraphNode{node}); !errors.Is(err, ErrWorkflowGraph) {
		t.Fatal("reference accepted without resolver")
	}
	invalid := []GraphNode{
		{ID: "n", ScriptRef: &ref, Script: `x = 1`},
		{ID: "n", ScriptRef: &ref, Action: "target"},
		{ID: "n", ScriptRef: &ref, Hysteresis: &WorkflowHysteresis{}},
		{ID: "n", ScriptRef: &ref, When: &GraphCondition{}},
		{ID: "n", ScriptRef: &ref, Retries: 1},
		{ID: "n", ScriptRef: &GraphScriptReference{Workflow: "library", Node: "missing"}},
	}
	for _, bad := range invalid {
		if _, err := c.Compile(bad.ID, []GraphNode{bad}); !errors.Is(err, ErrWorkflowGraph) {
			t.Errorf("invalid script reference accepted: %+v", bad)
		}
	}
	var tooMany []GraphNode
	for i := range 5 {
		step := GraphNode{ID: fmt.Sprintf("step%d", i), ScriptRef: &ref}
		if i < 4 {
			step.Next = fmt.Sprintf("step%d", i+1)
		}
		tooMany = append(tooMany, step)
	}
	tooMany[2].ScriptRef, tooMany[2].Script = nil, source
	if _, err := c.Compile("step0", tooMany); err == nil || !strings.Contains(err.Error(), "最多 4 个") {
		t.Fatal("inline and referenced steps should share the script budget")
	}
}

func unusedScriptAction(GraphNode, []byte) error {
	return errors.New("unexpected action")
}
