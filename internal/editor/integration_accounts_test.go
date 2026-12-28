//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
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
