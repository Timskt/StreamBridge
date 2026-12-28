//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/automation"
)

func TestIntegrationAccountScopes(t *testing.T) {
	s := testEditor(t)
	graph := workflowScheduleExample()
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	account := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Read: []string{"web:last_event"}, Write: []string{"web:last_event", "camera:temp"}, Workflows: []string{"sensor"}, Recordings: []string{"cam#door"}}
	data, err := json.Marshal([]monitorAccount{account})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("configure integration account")
	}
	call := func(path, body string, want int) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, s.Address()+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+account.Code)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", s.Address())
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d", method, path, w.Code, want)
		}
		return w.Body.String()
	}
	for _, path := range []string{"/api/config", "/api/status", "/api/preview?source=cam", "/api/variables?view=keys", "/api/variables?key=last_event&key=temp", "/api/variables?namespace=camera&key=temp", "/api/workflow/graphs"} {
		call(path, "", 403)
	}
	body := call("/api/variables", `{"operation":"set","ttl_seconds":60,"namespace":"camera","key":"temp","type":"number","value":23}`, 200)
	if strings.Contains(body, "23") || strings.Contains(body, "revision") {
		t.Fatal("write-only response exposed state")
	}
	call("/api/variables", `{"operation":"increment","namespace":"camera","key":"temp","delta":1,"ttl_seconds":60}`, 403)
	call("/api/variables", `{"operation":"set","ttl_seconds":60,"key":"temp","type":"number","value":42}`, 403)
	call("/api/recording/trigger", `{"source":"cam"}`, 403)
	call("/api/recording/trigger", `{"source":"cam#door"}`, 409)
	const input = "/api/workflow/input"
	call(input, `{"event_id":"blocked","node_id":"set_variable"}`, 403)
	call(input, `{"event_id":"blocked","node_id":"graph.other"}`, 403)
	event := `{"event_id":"relay-1","node_id":"graph.sensor","payload":{"trigger":"ok"}}`
	result := call(input, event, 200)
	if strings.Contains(result, "trace") || strings.Contains(result, "input") {
		t.Fatal("workflow response leaked execution metadata")
	}
	call(input, event, 409)
	if !strings.Contains(call("/api/variables?key=last_event", "", 200), "ok") {
		t.Fatal("permitted graph did not write variable")
	}
	revision++
	graph.Nodes[0].Payload = json.RawMessage(`{"key":"private","type":"string","ttl_seconds":60}`)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	call(input, strings.Replace(event, "relay-1", "relay-2", 1), 403)
}

func TestIntegrationDebounceReconfiguration(t *testing.T) {
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	graph := workflowScheduleExample()
	graph.DebounceMS = 60000
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	account := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Write: []string{"web:last_event"}, Workflows: []string{graph.ID}}
	data, err := json.Marshal([]monitorAccount{account})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("configure integration")
	}
	send := func(id string, want int) {
		t.Helper()
		req := workflowInputRequest(s, `{"event_id":"`+id+`","node_id":"graph.sensor","payload":{"trigger":"sample"}}`)
		req.Header.Set("Authorization", "Bearer "+account.Code)
		out := httptest.NewRecorder()
		s.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("status %d want %d", out.Code, want)
		}
	}
	send("queued", 202)
	if s.workflow.PendingCount() != 1 {
		t.Fatal("missing pending event")
	}
	revision++
	graph.Nodes[0].Next = "record"
	graph.Nodes = append(graph.Nodes, automation.GraphNode{ID: "record", Action: "recording_trigger", Payload: json.RawMessage(`{"source":"cam#door"}`)})
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	if s.workflow.PendingCount() != 0 {
		t.Fatal("obsolete event survived graph replacement")
	}
	send("denied", 403)
	if s.workflow.PendingCount() != 0 || len(s.workflow.History()) != 0 {
		t.Fatal("denied event was admitted")
	}
	account.Recordings = []string{"cam#door"}
	if _, ok := s.integrationRevision(graph.ID, &account); !ok {
		t.Fatal("fully granted graph rejected")
	}
	if allocs := testing.AllocsPerRun(100, func() { s.integrationRevision(graph.ID, &account) }); allocs != 0 {
		t.Fatalf("admission allocations %v", allocs)
	}
}

func TestIntegrationMappingUsesCanonicalFields(t *testing.T) {
	graph := workflowScheduleExample()
	for _, payload := range []string{
		`{"key":"first","key":"last","type":"string","ttl_seconds":60}`,
		`{"key":"name","KEY":"other","type":"string","ttl_seconds":60}`,
		`{"namespace":"web","Namespace":"camera","key":"name","type":"string","ttl_seconds":60}`,
	} {
		graph.Nodes[0].Payload = json.RawMessage(payload)
		if _, err := compileEditorGraphs([]workflowGraphDefinition{graph}); err == nil {
			t.Fatal("ambiguous destination accepted")
		}
	}
}

func TestIntegrationSceneScopes(t *testing.T) {
	account := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{"sensor"}, Scenes: []string{"cam/main/banner/overlay"}}
	data, err := json.Marshal([]monitorAccount{account})
	s := testEditor(t)
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("configure scoped scene")
	}
	graph := workflowScheduleExample()
	graph.Nodes[0] = automation.GraphNode{ID: graph.Entry, Action: "director_scene", Payload: json.RawMessage(`{"action":"trigger","source":"cam","filter":"main","scene":"banner","id":"msg","mode":"overlay","ttl_seconds":10}`)}
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	if _, ok := s.integrationRevision(graph.ID, &account); !ok {
		t.Fatal("exact scene grant rejected")
	}
	if got := testing.AllocsPerRun(100, func() { s.integrationRevision(graph.ID, &account) }); got != 0 {
		t.Fatalf("warm grant check allocations %v", got)
	}
	for _, other := range []string{"cam/main/banner/insert", "cam/main/other/overlay", "other/main/banner/overlay", "cam/other/banner/overlay"} {
		wrong := account
		wrong.Scenes = []string{other}
		if _, ok := s.integrationRevision(graph.ID, &wrong); ok {
			t.Fatal("different destination admitted")
		}
	}
	for _, invalid := range []string{"cam/main/banner/*", "cam/../banner/overlay", "cam/main/banner/overlay/extra", "cam/main/banner/cancel", "cam//banner/overlay"} {
		if validSceneGrant(invalid) {
			t.Fatal("invalid scene grant accepted")
		}
	}
	for _, payload := range []string{
		`{"action":"cancel","source":"cam","filter":"main","id":"msg"}`,
		`{"action":"renew","source":"cam","filter":"main","id":"msg","ttl_seconds":10}`,
		`{"action":"trigger","source":"cam","filter":"main","scene":"banner","id":"msg","mode":"insert","ttl_seconds":10}`,
	} {
		revision++
		graph.Nodes[0].Payload = json.RawMessage(payload)
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
		if _, ok := s.integrationRevision(graph.ID, &account); ok {
			t.Fatal("changed scene operation admitted")
		}
	}
}
