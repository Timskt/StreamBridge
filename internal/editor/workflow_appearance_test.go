//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/automation"
	"streambridge/internal/mqttclient"
)

func TestWorkflowAppearanceRejectsDynamicOrAmbiguousTargets(t *testing.T) {
	const valid = `{"source":"cam#wide","filter":"main","rule":"insert","action":"trigger","event":"alarm"}`
	for _, tc := range []struct {
		name, payload, mapping string
		valid                  bool
	}{
		{name: "configured event", payload: valid, valid: true},
		{name: "configured cancel", payload: `{"source":"cam","filter":"main","rule":"insert","action":"cancel"}`, valid: true},
		{name: "entire event"},
		{name: "event mapping", payload: valid, mapping: "/source"},
		{name: "duplicate target", payload: `{"source":"cam","source":"other","filter":"main","rule":"insert","action":"trigger"}`},
		{name: "case folded target", payload: `{"Source":"cam","filter":"main","rule":"insert","action":"trigger"}`},
		{name: "missing target", payload: `{"source":"cam","filter":"main","action":"trigger"}`},
		{name: "unexpected field", payload: `{"source":"cam","filter":"main","rule":"insert","action":"trigger","ttl_seconds":4}`},
		{name: "event on cancel", payload: `{"source":"cam","filter":"main","rule":"insert","action":"cancel","event":"alarm"}`},
		{name: "status", payload: `{"source":"cam","filter":"main","rule":"insert","action":"status"}`},
		{name: "pause", payload: strings.Replace(valid, `"trigger","event":"alarm"`, `"pause"`, 1)},
		{name: "resume", payload: strings.Replace(valid, `"trigger","event":"alarm"`, `"resume"`, 1)},
		{name: "skip next", payload: strings.Replace(valid, `"trigger","event":"alarm"`, `"skip_next"`, 1)},
		{name: "undo skip", payload: strings.Replace(valid, `"trigger","event":"alarm"`, `"undo_skip"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := workflowScheduleExample()
			graph.Nodes[0] = automation.GraphNode{ID: graph.Entry, Action: "appearance", Payload: json.RawMessage(tc.payload), ValuePath: tc.mapping}
			programs, err := compileEditorGraphs([]workflowGraphDefinition{graph})
			if (err == nil) != tc.valid {
				t.Fatalf("compile returned %v", err)
			}
			if !tc.valid {
				return
			}
			_, err = programs[graph.ID].Walk([]byte(`{"source":"other","event":"overwrite"}`), func(_ automation.GraphNode, payload []byte) error {
				if string(payload) != tc.payload {
					t.Fatal("input overrode the configured command")
				}
				return validateWorkflowAction("appearance", payload)
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkflowAppearanceYAMLRoundTrip(t *testing.T) {
	s := testEditor(t)
	const example = `id: alert
entry: notice
nodes:
  - id: notice
    action: appearance
    payload: {source: "cam#wide", filter: virtual-cam-wide, rule: insert, action: trigger, event: alarm}
`
	imported := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: example}, http.StatusOK)
	var response workflowGraphCommand
	if err := json.Unmarshal(imported.Body.Bytes(), &response); err != nil || response.Graph == nil || !response.Graph.Paused {
		t.Fatal("expected paused appearance draft", err)
	}
	command, valid := decodeWorkflowAppearance(response.Graph.Nodes[0].Payload)
	if !valid || command.Source != "cam#wide" || command.Filter != "virtual-cam-wide" || command.Rule != "insert" || command.Action != "trigger" || command.Event != "alarm" {
		t.Fatal("YAML import changed the appearance destination")
	}
	exported := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: response.Graph}, http.StatusOK)
	var file workflowGraphCommand
	if err := json.Unmarshal(exported.Body.Bytes(), &file); err != nil {
		t.Fatal(err)
	}
	file.Operation = "import_yaml"
	if roundTrip := graphCommand(t, s, file, http.StatusOK); roundTrip.Body.String() != imported.Body.String() {
		t.Fatal("YAML round trip changed the appearance command")
	}
}

func TestWorkflowAppearanceRestrictedIngress(t *testing.T) {
	const grant = "cam#wide/main/insert/trigger/alarm"
	for _, invalid := range []string{"cam/main/insert", "cam/main/*/trigger", "cam/main/insert/status",
		"cam/main/insert/pause", "cam/main/insert/resume", "cam/main/insert/skip_next", "cam/main/insert/undo_skip",
		"cam/main/insert/cancel/alarm", "cam/main/insert/trigger/", "cam/main/insert/trigger/a/b"} {
		if validAppearanceGrant(invalid) {
			t.Fatalf("invalid appearance grant accepted: %q", invalid)
		}
	}
	account := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{"sensor"}, Appearances: []string{grant}}
	legacy := monitorAccount{ID: "old", Role: "integration", Code: rand.Text(), Workflows: []string{"sensor"}, Scenes: []string{"cam/main/insert/overlay"}}
	s := testEditor(t)
	accounts, err := json.Marshal([]monitorAccount{account, legacy})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("could not configure appearance grants")
	}
	graph := workflowScheduleExample()
	node := automation.GraphNode{ID: "start", Action: "appearance", Payload: json.RawMessage(`{"source":"cam#wide","filter":"main","rule":"insert","action":"trigger","event":"alarm"}`)}
	graph.Entry = "check"
	graph.Nodes = []automation.GraphNode{
		{ID: graph.Entry, When: &automation.GraphCondition{Path: "/permit", Operator: "exists"}, Next: node.ID, Else: "end"},
		node,
		{ID: "end", Script: "value = 0"},
	}
	var revision uint64
	save := func() {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, http.StatusOK)
		revision++
	}
	post := func(id string, a monitorAccount, want int) {
		t.Helper()
		request := workflowInputRequest(s, `{"event_id":"`+id+`","node_id":"graph.sensor","payload":{}}`)
		request.Header.Set("Authorization", "Bearer "+a.Code)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s: status %d want %d. %s", id, response.Code, want, response.Body.String())
		}
	}
	save()
	post("exact", account, http.StatusOK)
	post("legacy", legacy, http.StatusForbidden)
	if got := testing.AllocsPerRun(100, func() { s.integrationRevision(graph.ID, &account) }); got != 0 {
		t.Fatalf("compiled grant checks allocated %.2f objects per admission", got)
	}
	message := mqttclient.WorkflowMessage{ID: "mqtt-correct", GraphID: graph.ID, SceneTriggers: true, AccountID: account.ID, Payload: []byte("{}")}
	if err := s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal("exact MQTT grant rejected", err)
	}
	for _, tc := range []struct {
		id, account string
		scenes      bool
	}{
		{"unbound", "", true}, {"scene-flag-off", account.ID, false}, {"legacy-scene-only", legacy.ID, true},
	} {
		message.ID, message.AccountID, message.SceneTriggers = tc.id, tc.account, tc.scenes
		if err := s.mqttWorkflowInput(t.Context(), message); err != automation.ErrWorkflowNode {
			t.Fatalf("%s: wanted MQTT admission denial, got %v", tc.id, err)
		}
	}
	for _, tc := range []struct{ name, payload string }{
		{"cancel", `{"source":"cam#wide","filter":"main","rule":"insert","action":"cancel"}`},
		{"event", `{"source":"cam#wide","filter":"main","rule":"insert","action":"trigger","event":"other"}`},
		{"virtual", `{"source":"cam","filter":"main","rule":"insert","action":"trigger","event":"alarm"}`},
		{"filter", `{"source":"cam#wide","filter":"other","rule":"insert","action":"trigger","event":"alarm"}`},
		{"rule", `{"source":"cam#wide","filter":"main","rule":"other","action":"trigger","event":"alarm"}`},
	} {
		graph.Nodes[1].Payload = json.RawMessage(tc.payload)
		save()
		// The sampled branch is a harmless script. All paths must have grants.
		post(tc.name, account, http.StatusForbidden)
		message.ID, message.AccountID, message.SceneTriggers = tc.name, account.ID, true
		if err := s.mqttWorkflowInput(t.Context(), message); err != automation.ErrWorkflowNode {
			t.Fatalf("%s: wanted MQTT admission denial, got %v", tc.name, err)
		}
	}
}
