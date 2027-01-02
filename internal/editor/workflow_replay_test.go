package editor

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
)

func TestWorkflowScriptDebugAndReplayUseIsolatedOriginalVersion(t *testing.T) {
	if app.Lite {
		t.Skip("requires Standard edition")
	}
	s := testEditor(t)
	t.Cleanup(s.workflowInput.replay.close)
	rev := uint64(0)
	graph := workflowGraphDefinition{ID: "probe", Entry: "calc", ReplayTTLSeconds: 60, Nodes: []automation.GraphNode{
		{ID: "calc", Script: `label = read("/sensor") + " °C"`, Next: "write"},
		{ID: "write", Action: "set_variable", Payload: json.RawMessage(`{"key":"meter","type":"string","ttl_seconds":60}`), ValuePath: "/label"},
	}}
	sample := json.RawMessage(`{"sensor":"sample-value"}`)
	debug := graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &graph.Nodes[0], Payload: sample}, 200)
	if !strings.Contains(debug.Body.String(), `"output":{"label":"sample-value °C"}`) || !strings.Contains(debug.Body.String(), `"side_effects":false`) {
		t.Fatalf("invalid debug response %s", debug.Body.String())
	}
	debug = graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &graph.Nodes[1], Payload: json.RawMessage(`{"label":"sample-value"}`)}, 200)
	if !strings.Contains(debug.Body.String(), `"valid":true`) || strings.Contains(debug.Body.String(), "sample-value") {
		t.Fatalf("debug leaked data %s", debug.Body.String())
	}
	vars, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := vars.Get(variablePrincipal, variableNamespace, "meter"); ok {
		t.Fatal("debug mutated live variable")
	}
	invalid := automation.GraphNode{ID: "bad", Script: `x = exec("do-not-reflect")`}
	response := graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &invalid}, 422)
	if strings.Contains(response.Body.String(), "do-not-reflect") {
		t.Fatal("syntax error reflected script")
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &rev, Graph: &graph}, 200)
	rev++
	input := httptest.NewRecorder()
	s.ServeHTTP(input, workflowInputRequest(s, `{"event_id":"replay-1","node_id":"graph.probe","payload":`+string(sample)+"}"))
	if input.Code != 200 || strings.Contains(input.Body.String(), "sample-value") {
		t.Fatalf("ingress %d %s", input.Code, input.Body.String())
	}
	value, found, err := vars.Get(variablePrincipal, variableNamespace, "meter")
	if err != nil || !found || string(value.JSON) != `"sample-value °C"` {
		t.Fatalf("variable not written correctly: %+v %v", value, err)
	}
	graph.Nodes[0].Script = `label = read("/later")`
	graph.Paused = true
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &rev, Graph: &graph}, 200)
	replay := workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &rev, EventID: "replay-1"}
	response = graphCommand(t, s, replay, 200)
	if !strings.Contains(response.Body.String(), `"valid":true`) || !strings.Contains(response.Body.String(), `"side_effects":false`) || strings.Contains(response.Body.String(), "sample-value") || strings.Contains(response.Body.String(), `"steps"`) {
		t.Fatalf("bad replay %s", response.Body.String())
	}
	latest, found, err := vars.Get(variablePrincipal, variableNamespace, "meter")
	if err != nil || !found || latest.Revision != value.Revision || len(s.workflow.History()) != 1 {
		t.Fatal("replay changed execution state")
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: graph.ID, Payload: sample, EventID: "replay-2"}, 409)
	s.workflowSimulateMu.Lock()
	graphCommand(t, s, replay, 429)
	s.workflowSimulateMu.Unlock()
	rev2 := uint64(2)
	graph.ReplayTTLSeconds = 0
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &rev2, Graph: &graph}, 200)
	graphCommand(t, s, replay, 404)
	if len(s.workflowInput.replay.refs()) != 0 {
		t.Fatal("disabling replay retained payloads")
	}
}

func TestWorkflowReplayBoundedExpiryAndShutdown(t *testing.T) {
	var log workflowReplayLog
	t.Cleanup(log.close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	now := time.Now()
	sample := workflowReplaySample{workflowReplayRef: workflowReplayRef{ID: "g", EventID: "e", Revision: 1, At: now, ExpiresAt: now.Add(time.Minute)}, payload: make([]byte, workflowRequestLimit)}
	for range 40 {
		log.add(ctx, sample)
	}
	if len(log.refs()) != workflowReplayBytes/workflowRequestLimit {
		t.Fatal("byte budget not applied")
	}
	sample.payload = []byte("small")
	for range 40 {
		log.add(ctx, sample)
	}
	if len(log.refs()) != workflowReplayCount {
		t.Fatal("entry budget not applied")
	}
	sample.payload[0] = 'x'
	copied, found := log.lookup("g", "e", 1)
	if !found || string(copied.payload) != "small" {
		t.Fatal("sample was not owned")
	}
	copied.payload[0] = 'x'
	copied, _ = log.lookup("g", "e", 1)
	if string(copied.payload) != "small" {
		t.Fatal("replay escaped sample ownership")
	}
	cancel()
	waitEmpty := func(log *workflowReplayLog) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			log.mu.Lock()
			empty := len(log.samples) == 0 && log.bytes == 0 && log.timer == nil
			log.mu.Unlock()
			if empty {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("sample cache or timer still retained")
	}
	waitEmpty(&log)
	var expiry workflowReplayLog
	t.Cleanup(expiry.close)
	sample.ExpiresAt = time.Now().Add(40 * time.Millisecond)
	expiry.add(t.Context(), sample)
	waitEmpty(&expiry)
}
