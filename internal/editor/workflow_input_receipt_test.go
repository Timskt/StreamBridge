//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/automation"
)

func TestWorkflowInputReceiptsRequireMatchingAuthorizedRequest(t *testing.T) {
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	graph := workflowScheduleExample()
	var version uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &version, Graph: &graph}, http.StatusOK)
	allowed := monitorAccount{ID: "sender", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Write: []string{"web:last_event"}}
	other := allowed
	other.ID, other.Code = "other", rand.Text()
	denied := allowed
	denied.ID, denied.Code, denied.Write = "unrelated", rand.Text(), []string{"web:other"}
	accounts, err := json.Marshal([]monitorAccount{allowed, other, denied})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("could not configure test accounts")
	}
	post := func(code, id, payload string, want int, status string) {
		t.Helper()
		request := workflowInputRequest(s, `{"node_id":"graph.sensor","payload":`+payload+`}`)
		request.Header.Set("Authorization", "Bearer "+code)
		request.Header.Set("X-Idempotency-Key", id)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != want || response.Header().Get("X-Workflow-Delivery") != status {
			t.Fatalf("unexpected response %d, delivery %q", response.Code, response.Header().Get("X-Workflow-Delivery"))
		}
		if want == http.StatusConflict && response.Header().Get("X-Workflow-Reason") != "duplicate" {
			t.Fatal("legacy duplicate contract changed")
		}
		for _, marker := range []string{"input-marker", id, code, allowed.ID, "last_event"} {
			if strings.Contains(response.Body.String(), marker) {
				t.Fatal("private request data in delivery response")
			}
		}
	}
	const payload = `{"trigger":"input-marker"}`
	post(allowed.Code, "accepted-event", payload, http.StatusOK, "")
	post(allowed.Code, "accepted-event", payload, http.StatusConflict, "succeeded")
	post(allowed.Code, "accepted-event", `{"trigger":"changed"}`, http.StatusConflict, "conflict")
	post(other.Code, "accepted-event", payload, http.StatusConflict, "conflict")
	post(s.Code(), "accepted-event", payload, http.StatusConflict, "conflict")
	post(denied.Code, "accepted-event", payload, http.StatusForbidden, "")
	post(allowed.Code, "failed-event", `{"trigger":10}`, http.StatusUnprocessableEntity, "")
	post(allowed.Code, "failed-event", `{"trigger":10}`, http.StatusConflict, "failed")
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	value, ok, err := store.Get(variablePrincipal, "web", "last_event")
	if err != nil || !ok || value.Revision != 1 {
		t.Fatal("duplicate or rejected delivery wrote another value")
	}
	version++
	graph.DebounceMS = 60000
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &version, Graph: &graph}, http.StatusOK)
	post(allowed.Code, "debounced-first", payload, http.StatusAccepted, "")
	post(allowed.Code, "debounced-first", payload, http.StatusConflict, "pending")
	post(allowed.Code, "debounced-second", payload, http.StatusAccepted, "")
	post(allowed.Code, "debounced-first", payload, http.StatusConflict, "superseded")
	version++
	graph.DebounceMS = 0
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &version, Graph: &graph}, http.StatusOK)
	post(allowed.Code, "debounced-second", payload, http.StatusConflict, "canceled")
}

func TestWorkflowInputReceiptConcurrentRedelivery(t *testing.T) {
	s := testEditor(t)
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	if err := store.EnablePersistence(variablePrincipal, automation.VariableSnapshot{}, func(snapshot automation.VariableSnapshot) error {
		close(entered)
		select {
		case <-release:
			return errVariablePersistence
		case <-time.After(3 * time.Second):
			return errVariablePersistence
		}
	}); err != nil {
		t.Fatal(err)
	}
	post := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, workflowInputRequest(s, `{"event_id":"retry","node_id":"set_variable","payload":{"key":"result","type":"number","value":55,"ttl_seconds":60}}`))
		return w
	}
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- post() }()
	select {
	case <-entered:
	case response := <-finished:
		t.Fatal("action finished before entering persistence", response.Code)
	case <-time.After(time.Second):
		t.Fatal("action did not start")
	}
	retry := post()
	close(release)
	if retry.Code != 409 || retry.Header().Get("X-Workflow-Delivery") != "processing" {
		t.Fatal("redelivery acknowledged an unfinished action")
	}
	if response := <-finished; response.Code != http.StatusUnprocessableEntity {
		t.Fatal("failed action was acknowledged")
	}
	if retry := post(); retry.Code != 409 || retry.Header().Get("X-Workflow-Delivery") != "failed" {
		t.Fatal("redelivery acknowledged a failed action")
	}
}

func TestWorkflowInputReceiptRejectsAmbiguousIdentity(t *testing.T) {
	s := testEditor(t)
	const valid = `{"event_id":"stable","node_id":"set_variable","payload":{"key":"result","type":"number","value":6,"ttl_seconds":60}}`
	for _, extra := range []string{`"event_id":"other",`, `"node_id":"recording_trigger",`, `"payload":null,`, ""} {
		request := workflowInputRequest(s, "{"+extra+valid[1:])
		if extra == "" {
			request.Header.Add("X-Idempotency-Key", "stable")
			request.Header.Add("X-Idempotency-Key", "other")
		}
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || response.Header().Get("X-Workflow-Delivery") != "" {
			t.Fatalf("ambiguous request accepted or disclosed delivery state, status %d", response.Code)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, workflowInputRequest(s, valid))
	if w.Code != http.StatusOK {
		t.Fatal("ambiguous request consumed the event ID")
	}
}
