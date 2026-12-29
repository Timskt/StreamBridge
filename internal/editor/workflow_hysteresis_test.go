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
)

func TestWorkflowHysteresisIsolatedReplayAndIngress(t *testing.T) {
	if app.Lite {
		t.Skip("requires Standard edition")
	}
	s := testEditor(t)
	const key = "temperature.hot"
	threshold := &automation.WorkflowHysteresis{Namespace: "business", Key: key, Path: "/temperature", High: json.RawMessage("30"), Low: json.RawMessage("27"), TTLSeconds: 60}
	graph := workflowGraphDefinition{ID: "temperature", Entry: "threshold", ReplayTTLSeconds: 60, Nodes: []automation.GraphNode{
		{ID: "threshold", Hysteresis: threshold, Next: "hot"},
		{ID: "hot", When: &automation.GraphCondition{Path: "/hot", Operator: "eq", Value: json.RawMessage("true")}, Next: "alert", Else: "show"},
		{ID: "alert", Script: `label = "高温"`, Next: "write"},
		{ID: "show", Script: `label = "正常"`, Next: "write"},
		{ID: "write", Action: "set_variable", ValuePath: "/label", Payload: json.RawMessage(`{"namespace":"business","key":"label","type":"string","ttl_seconds":60}`)},
	}}
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	revision++
	allowed := monitorAccount{ID: "allowed", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Read: []string{"business:" + key}, Write: []string{"business:" + key, "business:label"}}
	writeOnly := allowed
	writeOnly.ID, writeOnly.Code, writeOnly.Read = "write-only", rand.Text(), nil
	data, err := json.Marshal([]monitorAccount{allowed, writeOnly})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("configure test service identities")
	}
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	read := func(key string, want string) automation.Variable {
		t.Helper()
		value, exists, err := store.Get(variablePrincipal, "business", key)
		if err != nil || string(value.JSON) != want || exists != (want != "") {
			t.Fatalf("%s: %s %v %v", key, value.JSON, exists, err)
		}
		return value
	}
	post := func(id, number, code string, expected int) string {
		t.Helper()
		request := workflowInputRequest(s, `{"event_id":"`+id+`","node_id":"graph.temperature","payload":{"temperature":`+number+`}}`)
		if code != "" {
			request.Header.Set("Authorization", "Bearer "+code)
		}
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != expected {
			t.Fatalf("%s: status %d want %d; %s", id, response.Code, expected, response.Body.String())
		}
		return response.Body.String()
	}
	sim := workflowGraphCommand{Operation: "simulate", Graph: &graph, Payload: json.RawMessage(`{"temperature":29}`)}
	if body := graphCommand(t, s, sim, 200).Body.String(); !strings.Contains(body, `"outcome":"unmatched"`) {
		t.Fatal(body)
	}
	sim.InitialHot = map[string]bool{"threshold": true}
	if body := graphCommand(t, s, sim, 200).Body.String(); !strings.Contains(body, `"outcome":"matched"`) {
		t.Fatal(body)
	}
	sim.InitialHot = map[string]bool{"write": true}
	graphCommand(t, s, sim, 400)
	post("write-only", "30", writeOnly.Code, http.StatusForbidden)
	read(key, "")
	read("label", "")
	post("high", "30", allowed.Code, http.StatusOK)
	high := read(key, "true")
	read("label", `"高温"`)
	post("high", "24", allowed.Code, http.StatusConflict)
	post("invalid", `"31"`, allowed.Code, http.StatusUnprocessableEntity)
	if read(key, "true").Revision != high.Revision {
		t.Fatal("repeated or invalid input wrote state")
	}
	post("in-band", "29", "", http.StatusOK)
	read(key, "true")
	post("low", "27", allowed.Code, http.StatusOK)
	read(key, "false")
	read("label", `"正常"`)
	post("cold-in-band", "29", allowed.Code, http.StatusOK)
	staysCold := read(key, "false")
	graph.Nodes[1].When.Value = json.RawMessage("false")
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	replay := workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &revision, EventID: "in-band"}
	if body := graphCommand(t, s, replay, 200).Body.String(); !strings.Contains(body, `"outcome":"matched"`) || strings.Contains(body, `"temperature":29`) || !strings.Contains(body, `"side_effects":false`) {
		t.Fatalf("replay must use the original shown-hot path without emitting the sample: %s", body)
	}
	if after := read(key, "false"); after.Revision != staysCold.Revision {
		t.Fatal("replay committed the previous high state")
	}
	pinned := revision
	revision++
	graph.Nodes[0].Hysteresis.Key = "other-state"
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	post("changed-target", "30", allowed.Code, http.StatusForbidden)
	graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: graph.ID, Revision: &pinned, EventID: "stale"}, http.StatusConflict)
	read("other-state", "")
}

func TestWorkflowHysteresisYAMLPreservesNumericLexemes(t *testing.T) {
	if app.Lite {
		t.Skip("requires Standard edition")
	}
	s := testEditor(t)
	const example = `id: sensor
entry: hold
nodes:
  - id: hold
    hysteresis:
      namespace: business
      key: temperature.hot
      path: /temperature
      high: 9007199254740993
      low: 9007199254740991
      ttl_seconds: 60
`
	imported := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: example}, 200)
	var graph workflowGraphCommand
	if err := json.Unmarshal(imported.Body.Bytes(), &graph); err != nil || graph.Graph == nil || string(graph.Graph.Nodes[0].Hysteresis.High) != "9007199254740993" {
		t.Fatal("import changed temperature threshold", err)
	}
	exported := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: graph.Graph}, 200)
	var file workflowGraphCommand
	if err := json.Unmarshal(exported.Body.Bytes(), &file); err != nil {
		t.Fatal(err)
	}
	file.Operation = "import_yaml"
	if body := graphCommand(t, s, file, 200).Body.String(); body != imported.Body.String() {
		t.Fatal("round-trip changed the threshold")
	}
}
