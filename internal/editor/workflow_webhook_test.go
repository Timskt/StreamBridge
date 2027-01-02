//go:build !lite && !liteweb

package editor

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
	"streambridge/internal/webhook"
)

const fixedWebhook = `{"receiver":"operations","level":"warning"}`

func TestWorkflowWebhookRejectsDynamicOrAmbiguousDestinations(t *testing.T) {
	for _, tc := range []struct{ name, payload, valuePath string }{
		{"whole event", "", ""},
		{"null", "null", ""},
		{"event pointer", fixedWebhook, "/receiver"},
		{"missing severity", `{"receiver":"operations"}`, ""},
		{"unknown severity", `{"receiver":"operations","level":"error"}`, ""},
		{"repeat receiver", `{"receiver":"operations","receiver":"override","level":"warning"}`, ""},
		{"case fold", `{"Receiver":"operations","level":"warning"}`, ""},
		{"wildcard receiver", `{"receiver":"*","level":"warning"}`, ""},
		{"host URL", `{"receiver":"http://127.0.0.1:1/events","level":"warning"}`, ""},
		{"additional URL", `{"receiver":"operations","level":"warning","url":"http://127.0.0.1:1/events"}`, ""},
		{"body", `{"receiver":"operations","level":"warning","body":{"arbitrary":true}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateWorkflowDeclaration(automation.GraphNode{ID: "notify", Action: "webhook", Payload: json.RawMessage(tc.payload), ValuePath: tc.valuePath}); err == nil {
				t.Fatal("invalid action was accepted")
			}
		})
	}
	s := testEditor(t)
	const yaml = `id: sensor
entry: notify
nodes:
  - id: notify
    action: webhook
    payload: {receiver: operations, level: warning}
`
	imported := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: yaml}, http.StatusOK)
	var response workflowGraphCommand
	if json.Unmarshal(imported.Body.Bytes(), &response) != nil || response.Graph == nil || !response.Graph.Paused {
		t.Fatal("expected paused Webhook draft")
	}
	command, ok := decodeWorkflowWebhook(response.Graph.Nodes[0].Payload)
	if !ok || command.Receiver != "operations" || command.Level != "warning" {
		t.Fatal("YAML import altered fixed parameters")
	}
	export := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: response.Graph}, http.StatusOK)
	if json.Unmarshal(export.Body.Bytes(), &response) != nil || response.YAML == "" {
		t.Fatal("expected workflow YAML export")
	}
	back := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: response.YAML}, http.StatusOK)
	if back.Body.String() != imported.Body.String() {
		t.Fatal("YAML round trip changed the graph")
	}
}

func TestWorkflowWebhookLiveGatewayReceiptsAndPermissions(t *testing.T) {
	s := testEditor(t)
	var siblingCalls atomic.Int64
	sibling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		siblingCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer sibling.Close()
	const testKey = "test-loopback-secret"
	type observed struct{ body, receipt, signature string }
	attempts := make(chan observed, 8)
	var mainCalls atomic.Int64
	accepted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2048))
		item := observed{string(body), r.Header.Get("X-StreamBridge-Event-ID"), r.Header.Get("X-StreamBridge-Signature")}
		attempt := mainCalls.Add(1)
		select {
		case attempts <- item:
		default:
			t.Error("unexpected extra delivery")
		}
		if attempt == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer accepted.Close()
	cfg := historyLocalConfig(t)
	cfg.Webhook = config.WebhookConfig{ID: "sibling", WorkflowEvents: true, Endpoint: sibling.URL}
	cfg.Webhooks = []config.WebhookConfig{
		{ID: "operations", WorkflowEvents: true, Endpoint: accepted.URL, Secret: testKey, MaxRetries: 1},
		{ID: "paused", WorkflowEvents: true, Endpoint: sibling.URL, Disabled: true},
	}
	stop := stopHistoryGateway(t, s, historyYAML(t, cfg))
	defer stop()
	defer s.workflowInput.replay.close()
	graph := workflowGraphDefinition{ID: "sensor", Entry: "notify", ReplayTTLSeconds: 10, Nodes: []automation.GraphNode{
		{ID: "notify", Action: "webhook", Payload: json.RawMessage(fixedWebhook)},
	}}
	var revision uint64
	save := func() {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, http.StatusOK)
		revision++
	}
	save()
	allowed := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Webhooks: []string{"operations"}}
	denied := monitorAccount{ID: "other", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Webhooks: []string{"sibling"}}
	accounts, err := json.Marshal([]monitorAccount{allowed, denied})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("configure test accounts")
	}
	for _, bad := range []monitorAccount{
		{ID: "bad", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Webhooks: []string{"*"}},
		{ID: "bad", Role: "integration", Code: rand.Text(), Webhooks: []string{"operations"}},
		{ID: "bad", Role: "viewer", Code: rand.Text(), Streams: []string{"camera"}, Webhooks: []string{"operations"}},
	} {
		data, _ := json.Marshal([]monitorAccount{bad})
		if s.ConfigureAccounts(string(data)) == nil {
			t.Fatal("invalid service account grant accepted")
		}
	}
	post := func(event, code string, want int) {
		t.Helper()
		request := workflowInputRequest(s, `{"event_id":"`+event+`","node_id":"graph.sensor","payload":{"private":"untrusted-test-data","receiver":"sibling","level":"critical"}}`)
		request.Header.Set("Authorization", "Bearer "+code)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("got HTTP %d, want %d: %s", response.Code, want, response.Body.String())
		}
	}
	simulation := graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: &graph}, http.StatusOK)
	if !strings.Contains(simulation.Body.String(), `"side_effects":false`) || strings.Contains(simulation.Body.String(), `"receipt"`) {
		t.Fatal("simulation returned a delivery receipt")
	}
	post("denied", denied.Code, http.StatusForbidden)
	message := mqttclient.WorkflowMessage{ID: "from-mqtt", GraphID: graph.ID, Payload: []byte(`{"private":"untrusted-test-data"}`)}
	if err := s.mqttWorkflowInput(t.Context(), message); !errors.Is(err, automation.ErrWorkflowNode) {
		t.Fatal("unbound MQTT reached webhook", err)
	}
	if state := s.gateway.WebhookStatuses()[0]; state.Pending != 0 || state.Failed != 0 || state.Sent != 0 {
		t.Fatal("unexpected queue activity before authorized input")
	}
	post("external-id-ignored", allowed.Code, http.StatusOK)
	post("external-id-ignored", allowed.Code, http.StatusConflict)
	engine, err := s.workflowForEditor()
	if err != nil {
		t.Fatal(err)
	}
	history := engine.History()
	if len(history) != 1 {
		t.Fatal("unexpected workflow history size", len(history))
	}
	trace := history[0].Trace
	if len(trace) != 1 || trace[0].Outcome != "queued" || trace[0].Receipt == "" {
		t.Fatalf("missing queue receipt: %+v", trace)
	}
	next := func() observed {
		t.Helper()
		select {
		case item := <-attempts:
			return item
		case <-time.After(4 * time.Second):
			t.Fatal("delivery timed out")
			return observed{}
		}
	}
	first, retry := next(), next()
	if first != retry || first.receipt != trace[0].Receipt {
		t.Fatal("retry changed the body, signature, or correlation ID")
	}
	mac := hmac.New(sha256.New, []byte(testKey))
	mac.Write([]byte(first.body))
	if first.signature != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("invalid notification signature")
	}
	var data struct {
		Type     string
		Time     time.Time
		Workflow webhook.WorkflowNotice
	}
	if json.Unmarshal([]byte(first.body), &data) != nil || data.Type != "streambridge.workflow" || data.Time.IsZero() || data.Workflow != (webhook.WorkflowNotice{Receiver: "operations", Level: "warning", Graph: "sensor", Node: "notify", Revision: revision, Origin: "http", Receipt: first.receipt}) {
		t.Fatal("fixed metadata did not arrive as configured")
	}
	for _, forbidden := range []string{"untrusted-test-data", "external-id-ignored", `"alert"`, "http://", testKey} {
		if strings.Contains(first.body, forbidden) {
			t.Fatal("notification included forbidden fields")
		}
	}
	message.AccountID, message.ID = allowed.ID, "external-id-ignored"
	if err := s.mqttWorkflowInput(t.Context(), message); !errors.Is(err, automation.ErrWorkflowDuplicate) {
		t.Fatal("MQTT bypassed HTTP deduplication", err)
	}
	message.ID = "mqtt-allowed"
	if err := s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	mqtt := next()
	if json.Unmarshal([]byte(mqtt.body), &data) != nil || data.Workflow.Origin != "mqtt" || mqtt.receipt == first.receipt {
		t.Fatal("distinct MQTT receipt missing")
	}
	deadline := time.Now().Add(2 * time.Second)
	var result webhook.Snapshot
	for {
		result = s.gateway.WebhookStatuses()[0]
		if result.Sent >= 2 || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if result.Sent != 2 || result.Retried != 1 || len(result.Recent) != 2 || result.Recent[0].Receipt != mqtt.receipt || result.Recent[1].Receipt != first.receipt || result.Recent[1].Outcome != "sent" || result.Recent[1].Attempts != 2 {
		t.Fatalf("delivery receipts did not reflect HTTP results: %+v", result)
	}
	checkWorkflowEnqueueMetrics(t, s, revision)
	graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &revision, EventID: "external-id-ignored"}, http.StatusOK)
	graph.Nodes[0].Payload = json.RawMessage(`{"receiver":"sibling","level":"critical"}`)
	save()
	post("new-destination", allowed.Code, http.StatusForbidden)
	graph.Nodes[0].Payload = json.RawMessage(`{"receiver":"paused","level":"warning"}`)
	save()
	post("paused-destination", s.code, http.StatusUnprocessableEntity)
	if siblingCalls.Load() != 0 || mainCalls.Load() != 3 || s.gateway.WebhookStatuses()[0].Pending != 0 {
		t.Fatal("unintended delivery or unreleased queue")
	}
}
