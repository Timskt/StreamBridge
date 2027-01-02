//go:build !lite && !liteweb

package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/automation"
)

// An accepted send belongs to the graph's ingress. Sender retries and the
// receiver's acknowledgement belong to their own delivery history.
func checkWorkflowEnqueueMetrics(t *testing.T, s *Server, revision uint64) {
	t.Helper()
	request := workflowRequest(s, http.MethodGet, "")
	request.URL.RawQuery = "view=metrics"
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	var metrics automation.WorkflowMetrics
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &metrics) != nil || len(metrics.Groups) != 2 || metrics.Runs != 2 {
		t.Fatal("expected two accepted sends")
	}
	for i, origin := range []string{"http", "mqtt"} {
		group := metrics.Groups[i]
		if group.Origin != origin || group.Revision != revision || group.Runs != 1 || group.Enqueued != 1 || group.Retries != 0 || group.NotRun["duplicate"] == 0 {
			t.Fatalf("unexpected send attribution: %+v", group)
		}
	}
}

func TestWorkflowMetricsEndpoint(t *testing.T) {
	s := testEditor(t)
	t.Cleanup(s.workflowInput.replay.close)
	const query = "view=metrics"
	request := func() *http.Request {
		r := workflowRequest(s, http.MethodGet, "")
		r.URL.RawQuery = query
		return r
	}
	check := func(r *http.Request, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("metrics response %d, want %d", w.Code, status)
		}
		for _, marker := range []string{s.Code(), "private-event", "private-data", "last_event", "library", "receipt", "payload", "trace"} {
			if strings.Contains(w.Body.String(), marker) {
				t.Fatal("unexpected private detail in metrics")
			}
		}
		if status == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("metrics must not be cached")
		}
		return w.Body.String()
	}
	bad := request()
	bad.Header.Del("Authorization")
	check(bad, 401)
	bad = request()
	bad.Header.Set("Origin", "https://foreign.invalid")
	check(bad, 403)
	bad = request()
	bad.Header.Set("Sec-Fetch-Site", "cross-site")
	check(bad, 403)
	bad = request()
	bad.Method = http.MethodPost
	check(bad, 405)
	bad = workflowRequest(s, http.MethodGet, "{}")
	bad.URL.RawQuery = query
	check(bad, 400)
	bad = request()
	bad.URL.RawQuery = query + "&" + query
	check(bad, 400)
	if !strings.Contains(check(request(), 200), `"groups":[]`) {
		t.Fatal("non-empty stats")
	}
	library, graph := sharedActionFixture()
	var revision uint64
	save := func(g *workflowGraphDefinition) {
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: g}, 200)
		revision++
	}
	save(&library)
	save(&graph)
	input := func(id, payload string, want int) {
		t.Helper()
		r := workflowInputRequest(s, `{"node_id":"graph.caller","event_id":"private-event-`+id+`","payload":`+payload+`}`)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal("input status", w.Code)
		}
	}
	input("one", `{"trigger":"private-data"}`, 200)
	input("two", `{}`, 422)
	input("one", `{"trigger":"private-data"}`, 409)
	graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: &graph, Payload: json.RawMessage(`{}`)}, 200)
	library.Nodes[0].ValuePath = "/new"
	save(&library)
	input("three", `{"new":"private-data"}`, 200)
	graphCommand(t, s, workflowGraphCommand{Operation: "trigger", Revision: &revision, ID: graph.ID, EventID: "private-event-manual", Payload: json.RawMessage(`{"new":"private-data"}`)}, 200)
	var m automation.WorkflowMetrics
	if err := json.Unmarshal([]byte(check(request(), 200)), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Groups) != 3 || m.Runs != 4 || m.NotRun != 1 || m.Limit != 128 {
		t.Fatal("wrong metrics", m)
	}
	current, manual, old := m.Groups[0], m.Groups[1], m.Groups[2]
	if current.NodeID != "graph.caller" || current.Revision != 3 || current.Origin != "http" || current.Runs != 1 || manual.Revision != 3 || manual.Origin != "manual" || manual.Runs != 1 || old.Revision != 2 || old.Origin != "http" || old.Runs != 2 || old.Failed != 1 || old.NotRun["duplicate"] != 1 || old.Failures["missing_value"] != 1 || old.Timing == nil {
		t.Fatalf("bad origin or revision %+v", m.Groups)
	}
}
