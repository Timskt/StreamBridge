package automation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const workflowTestProgram = `# collect and validate the current reading
c = round(read("/sensors/0/temperature"), 1)
label = choose(c >= 30, "高温 ", "正常 ") + text(c) + " °C"
valid = fresh("/at", 60) && !exists("/fault")
count = read("/counter") + 1
`

const workflowTestPayload = `{"sensors":[{"temperature":30.08}],"counter":9007199254740993,"at":1000}`

func TestWorkflowScriptProjectionAndClock(t *testing.T) {
	first := GraphNode{ID: "projection", Script: workflowTestProgram, Next: "check"}
	program, err := CompileWorkflowGraph(first.ID, []GraphNode{
		first,
		{ID: "check", When: &GraphCondition{Path: "/valid", Operator: "eq", Value: json.RawMessage("true")}, Next: "write"},
		{ID: "write", Action: "set_variable", Payload: json.RawMessage(`{"key":"overlay"}`), ValuePath: "/label"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at   int64
		want bool
	}{{999, false}, {1000, true}, {1059, true}, {1060, false}} {
		called := false
		trace, err := program.WalkAt(t.Context(), []byte(workflowTestPayload), time.Unix(tc.at, 0), func(node GraphNode, data []byte) error {
			called = true
			if node.ID != "write" || string(data) != `{"key":"overlay","value":"高温 30.1 °C"}` {
				t.Fatalf("bad action %s: %s", node.ID, data)
			}
			return nil
		})
		if err != nil || called != tc.want || trace[0].Action != "script" {
			t.Fatalf("time %d: %+v %v", tc.at, trace, err)
		}
	}
	debug, trace, err := DebugWorkflowNode(t.Context(), first, []byte(workflowTestPayload), time.Unix(1010, 0), func(GraphNode, []byte) error { t.Fatal("debug followed successor"); return nil })
	if err != nil || len(trace) != 1 || debug.Next != "check" || string(debug.Output) != `{"c":30.1,"count":9007199254740994,"label":"高温 30.1 °C","valid":true}` {
		t.Fatalf("debug=%s trace=%v err=%v", debug.Output, trace, err)
	}
}

func TestWorkflowScriptRejectsUnboundedOrUnknownSyntax(t *testing.T) {
	invalid := []string{
		"# blank", "x = 2\nx = 3", "x = later\nlater = 2", "v = read(path)", "v = read(\"/a/~5\")",
		"v = http.Get(\"url\")", "v = []string{}", "v = now()", "v = func() int {return 42}()", "v = x.y", "v = &true", "v = 1<<60", "v = read(\"/k\")[0]", "v = 1e999999",
		"v = fresh(\"/time\",0)", "v = fresh(\"/time\",86401)", "v = choose(true,1)",
		"v = " + strings.Repeat("!", scriptMaxDepth) + "true", strings.Repeat(" ", scriptMaxBytes) + "v = 0",
		"v = " + strings.Repeat("exists(\"/s\") || ", 8) + "exists(\"/s\")",
		"a=0\nb=1\nc=2\nd=3\ne=4\nf=5\ng=6\nh=7\ni=8",
	}
	for _, code := range invalid {
		if _, err := CompileWorkflowGraph("p", []GraphNode{{ID: "p", Script: code}}); !errors.Is(err, ErrWorkflowGraph) {
			t.Fatalf("accepted %s: %v", code, err)
		}
	}
	for _, node := range []GraphNode{{ID: "p", Script: "a=1", Action: "recording_trigger"}, {ID: "p", Script: "a=1", When: &GraphCondition{Operator: "exists"}}, {ID: "p", Script: "a=1", ValuePath: "/reading"}} {
		if _, err := CompileWorkflowGraph("p", []GraphNode{node}); !errors.Is(err, ErrWorkflowGraph) {
			t.Fatal("mixed node accepted")
		}
	}
}

func TestWorkflowScriptFailureStopsDownstreamAndReportsLine(t *testing.T) {
	for _, expr := range []string{"read(\"/absent\")", "1 / 0", "round(1, 10)", "true + 1", "read(\"/array\")", "1e99 * 1e99", "read(\"/text\")+read(\"/text\")"} {
		graph, err := CompileWorkflowGraph("p", []GraphNode{{ID: "p", Script: "a=1\nb=" + expr, Next: "write"}, {ID: "write", Action: "emit"}})
		if err != nil {
			t.Fatal(err)
		}
		payload := []byte(`{"array":[1],"text":"` + strings.Repeat("z", 600) + `"}`)
		trace, err := graph.Walk(payload, func(GraphNode, []byte) error { t.Fatal("downstream action ran"); return nil })
		if err == nil || len(trace) != 1 || trace[0].Line != 2 || trace[0].Issue == "" || strings.Contains(trace[0].Issue, "zzz") {
			t.Fatalf("%s: %+v %v", expr, trace, err)
		}
	}
	script, err := compileWorkflowScript(`a = choose(exists("/missing"),read("/missing"),-3)
b = true || (1/0 > 3)
c = (a + 4)/3
d = text(null) + text(false)
e = a != 5 && a <= -2`)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := script.run(t.Context(), []byte("{}"), time.Now())
	if err != nil || string(data) != `{"a":-3,"b":true,"c":0.333333333,"d":"nullfalse","e":true}` {
		t.Fatalf("bad short-circuit or formatting %s %v", data, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := script.run(ctx, []byte("{}"), time.Now()); !errors.Is(err, errScriptBudget) {
		t.Fatalf("ignored cancellation: %v", err)
	}
}

func BenchmarkWorkflowScriptProjection(b *testing.B) {
	program, err := compileWorkflowScript(workflowTestProgram)
	if err != nil {
		b.Fatal(err)
	}
	payload := []byte(workflowTestPayload)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := program.run(b.Context(), payload, time.Unix(1030, 0)); err != nil {
			b.Fatal(err)
		}
	}
}
