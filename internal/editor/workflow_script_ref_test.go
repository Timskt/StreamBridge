package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/mqttclient"
)

func TestWorkflowScriptReferenceExecutionAndHistoricalReplay(t *testing.T) {
	if app.Lite {
		t.Skip("requires Standard edition")
	}
	s := testEditor(t)
	t.Cleanup(s.workflowInput.replay.close)
	var revision uint64
	save := func(graph *workflowGraphDefinition, want int) {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: graph}, want)
		if want == http.StatusOK {
			revision++
		}
	}
	source := workflowGraphDefinition{ID: "library", Entry: "convert", Paused: true, Nodes: []automation.GraphNode{
		{ID: "convert", Script: `label = read("/value") + " °C"`, Next: "ignore"},
		{ID: "ignore", Action: "set_variable", ValuePath: "/label", Payload: json.RawMessage(`{"key":"private-result","type":"string","ttl_seconds":60}`)},
	}}
	caller := workflowGraphDefinition{ID: "display", Entry: "compute", ReplayTTLSeconds: 60, Nodes: []automation.GraphNode{
		{ID: "compute", ScriptRef: &automation.GraphScriptReference{Workflow: source.ID, Node: "convert"}, Next: "publish"},
		{ID: "publish", Action: "set_variable", ValuePath: "/label", Payload: json.RawMessage(`{"key":"display-result","type":"string","ttl_seconds":60}`)},
	}}
	save(&caller, http.StatusUnprocessableEntity)
	save(&source, http.StatusOK)
	save(&caller, http.StatusOK)
	original := revision
	payload := json.RawMessage(`{"value":"23"}`)
	command := workflowGraphCommand{Operation: "simulate", Graph: &caller, Inspect: true, Payload: payload}
	simulation := graphCommand(t, s, command, http.StatusOK)
	if got := simulation.Body.String(); !strings.Contains(got, `"value":{"label":"23 °C"}`) || strings.Contains(got, "ignore") || !strings.Contains(got, `"valid":true`) {
		t.Fatalf("caller simulation: %s", got)
	}
	debug := graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &caller.Nodes[0], Payload: payload}, http.StatusOK)
	if got := debug.Body.String(); !strings.Contains(got, `"output":{"label":"23 °C"}`) || strings.Contains(got, "ignore") {
		t.Fatalf("caller debug: %s", got)
	}
	owned := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: &caller}, http.StatusOK)
	var file struct{ YAML string }
	if err := json.Unmarshal(owned.Body.Bytes(), &file); err != nil {
		t.Fatal(err)
	}
	decoded, err := parseWorkflowYAML(file.YAML)
	if err != nil || len(decoded.Nodes) != len(caller.Nodes) || decoded.Nodes[0].ScriptRef == nil ||
		*decoded.Nodes[0].ScriptRef != *caller.Nodes[0].ScriptRef || decoded.Nodes[0].Script != "" || strings.Contains(file.YAML, " °C") {
		t.Fatalf("reference must survive YAML preview without copying code: %v", err)
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: file.YAML}, http.StatusOK)
	collection := workflowYAMLSet{Schema: workflowSetSchema, Graphs: []workflowGraphDefinition{caller, source}}
	data, err := encodeWorkflowYAML(collection, workflowSetYAMLLimit)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = parseWorkflowSet([]byte(data), true); err != nil {
		t.Fatal(err)
	}
	if _, _, err = parseWorkflowSet([]byte(data), false); err != nil {
		t.Fatal(err)
	}
	account := monitorAccount{
		ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{caller.ID}, Write: []string{"web:display-result"},
	}
	config, err := json.Marshal([]monitorAccount{account})
	if err != nil || s.ConfigureAccounts(string(config)) != nil {
		t.Fatal("configure caller-only credentials")
	}
	input := func(graph, id string, want int) {
		t.Helper()
		req := workflowInputRequest(s, `{"event_id":"`+id+`","node_id":"graph.`+graph+`","payload":`+string(payload)+`}`)
		req.Header.Set("Authorization", "Bearer "+account.Code)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, req)
		if response.Code != want || strings.Contains(response.Body.String(), "trace") {
			t.Fatalf("caller-only ingress: %d %s", response.Code, response.Body)
		}
	}
	input(source.ID, "provider-denied", http.StatusForbidden)
	if !caller.permitsMQTT(mqttclient.WorkflowMessage{}) {
		t.Fatal("pure reference changed MQTT admission")
	}
	input(caller.ID, "original", http.StatusOK)
	vars, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	value := func(want string) {
		t.Helper()
		if got, exists, err := vars.Get(variablePrincipal, variableNamespace, "display-result"); err != nil || !exists || string(got.JSON) != want {
			t.Fatalf("caller output %s, exists %t, error %v", got.JSON, exists, err)
		}
		if _, exists, err := vars.Get(variablePrincipal, variableNamespace, "private-result"); err != nil || exists {
			t.Fatalf("provider action ran: exists %t error %v", exists, err)
		}
	}
	value(`"23 °C"`)
	source.Nodes[0].Script = `label = "new " + read("/new_value")`
	save(&source, http.StatusOK)
	if got := graphCommand(t, s, command, http.StatusOK).Body.String(); !strings.Contains(got, `"valid":false`) {
		t.Fatalf("simulation used obsolete source program: %s", got)
	}
	if got := graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: caller.ID, Revision: &original, EventID: "original"}, http.StatusOK).Body.String(); !strings.Contains(got, `"valid":true`) || strings.Contains(got, "23 °C") {
		t.Fatalf("historical replay failed or exposed projection: %s", got)
	}
	value(`"23 °C"`)
	payload = json.RawMessage(`{"new_value":"27"}`)
	input(caller.ID, "updated", http.StatusOK)
	value(`"new 27"`)
	graphCommand(t, s, workflowGraphCommand{Operation: "delete", Revision: &revision, ID: source.ID}, http.StatusUnprocessableEntity)
	source.Nodes = source.Nodes[1:]
	source.Entry = source.Nodes[0].ID
	save(&source, http.StatusUnprocessableEntity)
	caller.Nodes[1].Payload = json.RawMessage(`{"key":"private-result","type":"string","ttl_seconds":60}`)
	save(&caller, http.StatusOK)
	input(caller.ID, "denied-after-edit", http.StatusForbidden)
}

func TestWorkflowScriptReferenceCancelsDebouncedCallerOnSourceChange(t *testing.T) {
	if app.Lite {
		t.Skip("requires Standard edition")
	}
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	var revision uint64
	save := func(graph *workflowGraphDefinition) {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: graph, Revision: &revision}, http.StatusOK)
		revision++
	}
	provider := workflowGraphDefinition{ID: "library", Paused: true, Entry: "script", Nodes: []automation.GraphNode{
		{ID: "script", Script: `count = 0`},
	}}
	caller := workflowGraphDefinition{ID: "caller", Entry: "script", DebounceMS: 60000, Nodes: []automation.GraphNode{
		{ID: "script", ScriptRef: &automation.GraphScriptReference{Workflow: provider.ID, Node: "script"}},
	}}
	unrelated := workflowGraphDefinition{ID: "unrelated", Entry: "script", DebounceMS: 60000, Nodes: []automation.GraphNode{
		{ID: "script", Script: `count = 100`},
	}}
	save(&provider)
	save(&caller)
	save(&unrelated)
	queue := func(id, graph string) {
		t.Helper()
		result, err := s.triggerWorkflowEvent(t.Context(), automation.WorkflowEvent{ID: id, NodeID: "graph." + graph, Origin: "http"})
		if err != nil || !result.Pending {
			t.Fatalf("queue %s: pending %t, error %v", graph, result.Pending, err)
		}
	}
	checkPending := func(want int) {
		t.Helper()
		if got := s.workflow.PendingCount(); got != want {
			t.Fatalf("pending %d, want %d", got, want)
		}
	}
	queue("old", caller.ID)
	queue("independent", unrelated.ID)
	checkPending(2)
	provider.Name = "Source library"
	save(&provider)
	checkPending(2)
	provider.Nodes[0].Script = `count = 1`
	save(&provider)
	checkPending(1)
	s.workflow.CancelPending("graph." + unrelated.ID)
	checkPending(0)
	queue("current", caller.ID)
	checkPending(1)
	if history := s.workflow.History(); len(history) != 0 {
		t.Fatalf("no pending event should run: %+v", history)
	}
}
