package automation

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkflowHysteresisProjectionAndBounds(t *testing.T) {
	step := GraphNode{ID: "threshold", Next: "observe", Hysteresis: &WorkflowHysteresis{
		Namespace: "business", Key: "temperature.hot", Path: "/temperature", TTLSeconds: 60,
		High: json.RawMessage(" 9.007199254740993e15 "), Low: json.RawMessage("9007199254740991"),
	}}
	for _, tc := range []struct {
		input, edge    string
		previous, want bool
	}{
		{"9007199254740993", "raised", false, true},
		{"9007199254740992", "steady", true, true},
		{"9007199254740991", "cleared", true, false},
		{"9007199254740992", "steady", false, false},
	} {
		input := `{"temperature":` + tc.input + `,"edge":"fake","hot":false,"text":"`
		input += strings.Repeat("<", workflowGraphEventLimit-48-len(input)-2) + `"}`
		debug, trace, err := DebugWorkflowNodeAtState(t.Context(), step, []byte(input), time.Now(), nilWorkflowAction, tc.previous)
		var output struct {
			Event json.RawMessage `json:"event"`
			Hot   bool            `json:"hot"`
			Edge  string          `json:"edge"`
		}
		if err != nil || len(trace) != 1 || debug.Next != "observe" || len(debug.Output) > workflowGraphEventLimit || json.Unmarshal(debug.Output, &output) != nil || string(output.Event) != input || output.Hot != tc.want || output.Edge != tc.edge {
			t.Fatalf("input %s, previous %v: debug bytes=%d, hot=%v, edge=%q, trace=%+v, error=%v", tc.input, tc.previous, len(debug.Output), output.Hot, output.Edge, trace, err)
		}
	}
	step.Next = ""
	graph, err := CompileWorkflowGraph(step.ID, []GraphNode{step})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{`{}`, `{"temperature":"30"}`, `{"temperature":1e1000000}`, `{"temperature":32,"pad":"` + strings.Repeat("x", workflowGraphEventLimit-40) + `"}`} {
		_, err := graph.WalkWithHysteresis(t.Context(), []byte(input), time.Now(), nilWorkflowAction, func(string, WorkflowHysteresis, WorkflowHysteresisZone) (bool, error) {
			t.Fatal("invalid input committed to the store")
			return false, nil
		})
		if err == nil {
			t.Fatal("accepted invalid threshold sample")
		}
	}
	step.Hysteresis.Low = step.Hysteresis.High
	if _, err := CompileWorkflowGraph(step.ID, []GraphNode{step}); !errors.Is(err, ErrWorkflowGraph) {
		t.Fatalf("accepted equal thresholds: %v", err)
	}
}

func nilWorkflowAction(GraphNode, []byte) error { return nil }

func TestWorkflowHysteresisAtomicUpdatesTTLAndPermission(t *testing.T) {
	now := time.Unix(200, 0)
	limits := testVariableLimits()
	limits.MaxEntries = 1
	v := newTestVariables(t, limits, func() time.Time { return now })
	if _, _, err := v.UpdateHysteresis("input", "business", "hot", hysteresisHot, time.Second); !errors.Is(err, ErrVariablePermission) {
		t.Fatalf("write-only principal read the state: %v", err)
	}
	var expected sync.WaitGroup
	var raised atomic.Int64
	for range 16 {
		expected.Go(func() {
			value, previous, err := v.UpdateHysteresis("admin", "business", "hot", hysteresisHot, time.Second)
			if err != nil || string(value.JSON) != "true" {
				t.Errorf("update failed: %s %v", value.JSON, err)
			}
			if !previous {
				raised.Add(1)
			}
		})
	}
	expected.Wait()
	if raised.Load() != 1 {
		t.Fatalf("raised %d edges", raised.Load())
	}
	if _, _, err := v.UpdateHysteresis("admin", "business", "other", hysteresisHot, time.Second); err == nil {
		t.Fatal("state bypassed storage capacity")
	}
	now = now.Add(800 * time.Millisecond)
	value, previous, err := v.UpdateHysteresis("admin", "business", "hot", hysteresisHold, time.Second)
	if err != nil || !previous || string(value.JSON) != "true" || !value.ExpiresAt.Equal(now.Add(time.Second)) {
		t.Fatalf("hold did not refresh TTL: %+v %t %v", value, previous, err)
	}
	now = now.Add(time.Second)
	value, previous, err = v.UpdateHysteresis("admin", "business", "hot", hysteresisHold, time.Second)
	if err != nil || previous || string(value.JSON) != "false" {
		t.Fatalf("expired value affected threshold: %+v %t %v", value, previous, err)
	}
	now = now.Add(time.Second)
	setTestVariable(t, v, "business", "hot", variableValue(VariableString, `"existing"`), time.Minute)
	if _, _, err := v.UpdateHysteresis("admin", "business", "hot", hysteresisHot, time.Second); !errors.Is(err, ErrVariableType) {
		t.Fatalf("overwrote non-Boolean variable: %v", err)
	}
}

func BenchmarkWorkflowHysteresisEvent(b *testing.B) {
	step := GraphNode{ID: "threshold", Hysteresis: &WorkflowHysteresis{
		Namespace: "business", Key: "temperature.hot", Path: "/temperature", TTLSeconds: 60,
		High: json.RawMessage("30"), Low: json.RawMessage("27"),
	}}
	graph, err := CompileWorkflowGraph(step.ID, []GraphNode{step})
	if err != nil {
		b.Fatal(err)
	}
	v := newTestVariables(b, testVariableLimits(), nil)
	resolve := func(_ string, spec WorkflowHysteresis, zone WorkflowHysteresisZone) (bool, error) {
		_, previous, err := v.UpdateHysteresis("admin", spec.Namespace, spec.Key, zone, time.Minute)
		return previous, err
	}
	event := []byte(`{"temperature":29.125}`)
	at := time.Now()
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := graph.WalkWithHysteresis(ctx, event, at, nilWorkflowAction, resolve); err != nil {
			b.Fatal(err)
		}
	}
}
