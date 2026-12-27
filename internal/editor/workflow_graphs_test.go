package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/automation"
)

func graphCommand(t *testing.T, s *Server, command workflowGraphCommand, status int) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	request := workflowRequest(s, http.MethodPost, string(data))
	request.URL.Path = "/api/workflow/graphs"
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s status %d want %d. %s", command.Operation, response.Code, status, response.Body.String())
	}
	return response
}

func TestWorkflowGraphLiveHTTPRevisionAndPrivateRestart(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow graph")
	}
	s := testEditor(t)
	rev := uint64(0)
	graph := &workflowGraphDefinition{ID: "temperature", Entry: "when", Paused: true, Nodes: []automation.GraphNode{
		{ID: "when", When: &automation.GraphCondition{Path: "/temperature", Operator: "gte", Value: json.RawMessage("25")}, Next: "record"},
		{ID: "record", Action: "set_variable", ValuePath: "/temperature", Payload: json.RawMessage("{\"key\":\"current_temp\",\"ttl_seconds\":30,\"type\":\"number\"}")},
	}}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &rev, Graph: graph}, 200)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &rev, Graph: graph}, 409)
	rev = 1
	sample := json.RawMessage("{\"temperature\":26.7}")
	simulation := graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: graph, Payload: sample}, 200)
	if !strings.Contains(simulation.Body.String(), "\"outcome\":\"matched\"") || strings.Contains(simulation.Body.String(), "\"temperature\":26.7") || !strings.Contains(simulation.Body.String(), "\"side_effects\":false") {
		t.Fatalf("simulation %s", simulation.Body.String())
	}
	trigger := workflowGraphCommand{Operation: "trigger", ID: graph.ID, EventID: "graph-test", Payload: sample}
	graphCommand(t, s, trigger, 409)
	vars, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := vars.Get(variablePrincipal, variableNamespace, "current_temp"); exists {
		t.Fatal("simulation modified live variables")
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "resume", Revision: &rev, ID: graph.ID}, 200)
	rev = 2
	bad := workflowGraphDefinition{ID: "bad", Entry: "one", Nodes: []automation.GraphNode{{ID: "one", Action: "shell"}}}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &rev, Graph: &bad}, 422)
	response := graphCommand(t, s, trigger, 200)
	if !strings.Contains(response.Body.String(), "\"revision\":2") || !strings.Contains(response.Body.String(), "\"outcome\":\"completed\"") || strings.Contains(response.Body.String(), "\"temperature\":26.7") {
		t.Fatalf("unexpected execution %s", response.Body.String())
	}
	graphCommand(t, s, trigger, 409)
	if value, exists, _ := vars.Get(variablePrincipal, variableNamespace, "current_temp"); !exists || string(value.JSON) != "26.7" {
		t.Fatal("live graph did not set variable")
	}
	httpInput := httptest.NewRecorder()
	s.ServeHTTP(httpInput, workflowInputRequest(s, "{\"event_id\":\"broker-1\",\"node_id\":\"graph.temperature\",\"payload\":{\"temperature\":24}}"))
	if httpInput.Code != 200 || !strings.Contains(httpInput.Body.String(), "unmatched") {
		t.Fatalf("HTTP ingress graph: %d %s", httpInput.Code, httpInput.Body.String())
	}
	mode, err := os.Stat(s.path + workflowGraphSuffix)
	if err != nil || checkPrivateFile(mode) != nil {
		t.Fatalf("workflow file is not private: %v", err)
	}
	restarted, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	graphCommand(t, restarted, workflowGraphCommand{Operation: "restore", Revision: &rev, RestoreRevision: 1}, 200)
	graphCommand(t, restarted, trigger, 409)
	rev = 3
	graphCommand(t, restarted, workflowGraphCommand{Operation: "delete", Revision: &rev, ID: graph.ID}, 200)
	graphCommand(t, restarted, trigger, 422)
}
