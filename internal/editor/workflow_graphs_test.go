package editor

import (
	"crypto/rand"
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

func TestWorkflowScriptRevisionIsScopedAndReadOnly(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow graph")
	}
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	graph := workflowGraphDefinition{ID: "sample", Paused: true, Entry: "_code", Nodes: []automation.GraphNode{
		{ID: "_code", Script: `label = "初始"`, Next: "other"},
		{ID: "other", Script: `result = "unrelated"`},
	}}
	var revision uint64
	command := workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}
	graphCommand(t, s, command, http.StatusOK)
	revision++
	graph.Nodes[0].Script = `label = "更新"`
	graphCommand(t, s, command, http.StatusOK)
	const query = "script_revision=1&workflow=sample&step=_code"
	for _, tc := range []struct {
		name, query, header, value string
		status                     int
	}{
		{"archive", query, "", "", http.StatusOK},
		{"missing version", "script_revision=3&workflow=sample&step=_code", "", "", http.StatusNotFound},
		{"missing step", "script_revision=1&workflow=sample&step=unknown", "", "", http.StatusNotFound},
		{"invalid version", "script_revision=0&workflow=sample&step=_code", "", "", http.StatusBadRequest},
		{"ambiguous", query + "&step=other", "", "", http.StatusBadRequest},
		{"cross origin", query, "Origin", "https://foreign.invalid", http.StatusForbidden},
		{"cross site", query, "Sec-Fetch-Site", "cross-site", http.StatusForbidden},
		{"read only", query, "Authorization", "Bearer " + s.readOnlyCode, http.StatusForbidden},
		{"unauthenticated", query, "Authorization", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := workflowRequest(s, http.MethodGet, "")
			req.URL.Path, req.URL.RawQuery = "/api/workflow/graphs", tc.query
			if tc.header != "" {
				req.Header.Set(tc.header, tc.value)
			}
			response := httptest.NewRecorder()
			s.ServeHTTP(response, req)
			if response.Code != tc.status {
				t.Fatalf("status %d, want %d", response.Code, tc.status)
			}
			if tc.status == http.StatusOK {
				var data map[string]string
				if json.Unmarshal(response.Body.Bytes(), &data) != nil || len(data) != 1 || data["script"] != `label = "初始"` {
					t.Fatal("archive must contain only the selected historical script")
				}
			} else if strings.Contains(response.Body.String(), `"script":`) {
				t.Fatal("failed lookup returned script content")
			}
		})
	}
	if s.workflowGraphs.Current.Revision != 2 || inlineWorkflowScript(s.workflowGraphs.graphAt("sample", 2), "_code") != graph.Nodes[0].Script || s.workflow != nil {
		t.Fatal("comparison modified the current version or executed a workflow")
	}
}

func TestWorkflowGraphInspectsOnlySubmittedSample(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow graph")
	}
	s := testEditor(t)
	graph := &workflowGraphDefinition{ID: "inspect", Paused: true, Entry: "project", Nodes: []automation.GraphNode{
		{ID: "project", Script: `kept = read("/reading")`, Next: "route"},
		{ID: "route", When: &automation.GraphCondition{Path: "/kept", Operator: "exists"}, Next: "write"},
		{ID: "write", Action: "set_variable", ValuePath: "/kept", Payload: json.RawMessage(`{"key":"inspect-test","type":"number","ttl_seconds":30}`)},
	}}
	command := workflowGraphCommand{Operation: "simulate", Inspect: true, Graph: graph, Payload: json.RawMessage(`{"reading":9007199254740993,"unread":"fake-irrelevant-value"}`)}
	response := graphCommand(t, s, command, http.StatusOK)
	type inspection struct {
		Valid       bool                            `json:"valid"`
		SideEffects bool                            `json:"side_effects"`
		Trace       []automation.WorkflowGraphTrace `json:"trace"`
		Steps       []automation.WorkflowSampleStep `json:"steps"`
	}
	decode := func(response *httptest.ResponseRecorder) inspection {
		t.Helper()
		var result inspection
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := decode(response)
	if !result.Valid || result.SideEffects || len(result.Trace) != 3 || len(result.Steps) != 3 || strings.Contains(response.Body.String(), "fake-irrelevant-value") {
		t.Fatalf("simulation %s", response.Body)
	}
	for i, want := range []struct{ id, next, value string }{
		{"project", "route", `{"kept":9007199254740993}`},
		{"route", "write", "9007199254740993"},
		{"write", "", `{"key":"inspect-test","ttl_seconds":30,"type":"number","value":9007199254740993}`},
	} {
		got := result.Steps[i]
		if got.ID != want.id || got.Next != want.next || string(got.Value) != want.value || got.Omitted {
			t.Errorf("step %d = %+v", i, got)
		}
	}
	command.Payload = json.RawMessage(`{"reading":"wrong type"}`)
	result = decode(graphCommand(t, s, command, http.StatusOK))
	if result.Valid || len(result.Trace) != 3 || result.Trace[2].Outcome != "failed" || len(result.Steps) != 3 || result.Steps[2].Next != "" || !strings.Contains(string(result.Steps[2].Value), `"value":"wrong type"`) {
		t.Fatalf("failed action inspection: %+v", result)
	}
	command.Payload = json.RawMessage(`{}`)
	result = decode(graphCommand(t, s, command, http.StatusOK))
	if result.Valid || len(result.Trace) != 1 || result.Trace[0].Line != 1 || len(result.Steps) != 1 || result.Steps[0].Next != "" || len(result.Steps[0].Value) != 0 {
		t.Fatalf("failed script inspection: %+v", result)
	}
	command.Inspect = false
	result = decode(graphCommand(t, s, command, http.StatusOK))
	if result.Valid || len(result.Trace) != 1 || result.Steps != nil {
		t.Fatalf("trace-only simulation changed: %+v", result)
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "replay", Inspect: true}, http.StatusBadRequest)
	command.Inspect = true
	encoded, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		header, value string
		status        int
	}{{"Authorization", "", http.StatusUnauthorized}, {"Origin", "https://cross-origin.invalid", http.StatusForbidden}} {
		request := workflowRequest(s, http.MethodPost, string(encoded))
		request.URL.Path = "/api/workflow/graphs"
		request.Header.Set(tc.header, tc.value)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != tc.status || strings.Contains(response.Body.String(), `"steps"`) {
			t.Errorf("sample inspection accepted %s: %d %s", tc.header, response.Code, response.Body)
		}
	}
	vars, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, err := vars.Get(variablePrincipal, variableNamespace, "inspect-test"); err != nil || exists || s.workflow != nil {
		t.Fatalf("simulation touched execution state: variable=%v error=%v", exists, err)
	}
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
