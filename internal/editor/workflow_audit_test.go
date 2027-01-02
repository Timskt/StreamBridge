package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
	"streambridge/internal/status"
)

func auditRequest(t *testing.T, s *Server, r *http.Request, want int) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("audit fixture returned %d, want uncached %d", w.Code, want)
	}
	return w.Body.String()
}

func readWorkflowAudit(t *testing.T, s *Server, graph string) workflowAuditView {
	t.Helper()
	r := workflowRequest(s, http.MethodGet, "")
	r.URL.RawQuery = "view=audit"
	if graph != "" {
		r.URL.RawQuery += "&graph=" + graph
	}
	data := auditRequest(t, s, r, 200)
	forbidden := []string{s.Code(), s.readOnlyCode, "private-", "last_event", "payload", "trace", "event_id", "node_id", "script_source", "graph.", "mqtt://", "Bearer "}
	for _, account := range s.accounts {
		forbidden = append(forbidden, account.Code)
	}
	for _, marker := range forbidden {
		if marker != "" && strings.Contains(data, marker) {
			t.Fatal("audit exposed a client-supplied value or a login code")
		}
	}
	var view workflowAuditView
	if json.Unmarshal([]byte(data), &view) != nil || view.Records == nil || view.Limit != workflowAuditLimit || view.TTLSeconds != 86400 {
		t.Fatal("invalid audit response")
	}
	return view
}

func TestWorkflowAuditAccessAndScope(t *testing.T) {
	s := testEditor(t)
	request := func() *http.Request {
		r := workflowRequest(s, http.MethodGet, "")
		r.URL.RawQuery = "view=audit"
		return r
	}
	if app.Lite {
		auditRequest(t, s, request(), 404)
		if s.auditWriter(httptest.NewRecorder(), workflowInputRequest(s, "{}"), "editor", nil) != nil || s.workflowAudit.entries != nil {
			t.Fatal("audit active in lightweight edition")
		}
		return
	}
	s.readOnlyCode = rand.Text()
	s.accounts = []monitorAccount{
		{ID: "private-observer", Role: "observer", Code: rand.Text(), Streams: []string{"local"}},
		{ID: "private-viewer", Role: "viewer", Code: rand.Text(), Streams: []string{"local"}},
		{ID: "relay", Role: "integration", Code: rand.Text(), Write: []string{"web:last_event"}},
	}
	r := request()
	r.Header.Del("Authorization")
	auditRequest(t, s, r, 401)
	r = request()
	r.Header.Set("Origin", "https://foreign.invalid")
	auditRequest(t, s, r, 403)
	r = request()
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	auditRequest(t, s, r, 403)
	for _, code := range []string{s.readOnlyCode, s.accounts[0].Code, s.accounts[1].Code, s.accounts[2].Code} {
		r = request()
		r.Header.Set("Authorization", "Bearer "+code)
		auditRequest(t, s, r, 403)
	}
	for _, bad := range []string{"&view=audit", "&name=x", "&graph=", "&graph=one&graph=two", "&graph=bad%2Fid", "&graph=%xx", "%xx", ";graph=one"} {
		r = request()
		r.URL.RawQuery += bad
		auditRequest(t, s, r, 400)
	}
	r = request()
	r.Method = http.MethodPost
	auditRequest(t, s, r, 405)
	r = workflowRequest(s, http.MethodGet, "{}")
	r.URL.RawQuery = "view=audit"
	auditRequest(t, s, r, 400)
	if len(readWorkflowAudit(t, s, "").Records) != 0 || s.workflow != nil || s.workflowGraphs != nil || s.workflowAudit.entries != nil {
		t.Fatal("observing audit allocated an engine or log entries")
	}
	for _, path := range []string{"/api/preview", "/api/source-history/replay", "/api/preview/rate", "/api/health", "/api/workflow/adapters"} {
		r = workflowRequest(s, http.MethodPost, "")
		r.URL.Path = path
		if s.auditWriter(httptest.NewRecorder(), r, "editor", nil) != nil {
			t.Fatal("wrapped an unrelated request")
		}
	}
	r = workflowRequest(s, http.MethodGet, "")
	r.URL.Path, r.URL.RawQuery = "/api/variables", "view=changes"
	if s.auditWriter(httptest.NewRecorder(), r, "editor", nil) != nil {
		t.Fatal("wrapped long polling")
	}
	for _, code := range []string{s.readOnlyCode, s.accounts[0].Code, s.accounts[1].Code, s.accounts[2].Code} {
		r = workflowInputRequest(s, `{"node_id":"graph.private-target","event_id":"private-attempt"}`)
		r.Header.Set("Authorization", "Bearer "+code)
		auditRequest(t, s, r, 403)
	}
	records := readWorkflowAudit(t, s, "").Records
	if len(records) != 4 || records[0].Account != "relay" || records[3].Role != "read_only" {
		t.Fatal("missing authenticated rejections")
	}
	for _, item := range records {
		if item.Decision != "denied" || item.State != "" || item.Status != 403 || item.At.IsZero() {
			t.Fatal("rejection misreported as an execution")
		}
	}
}

func TestWorkflowAuditPreservesBodyLimitClose(t *testing.T) {
	if app.Lite {
		t.Skip("Standard audit")
	}
	s := testEditor(t)
	server := httptest.NewServer(s)
	defer server.Close()
	// Use valid JSON right up to the limit so that the decoder must reach it.
	body := `{"event_id":"private-id","node_id":"set_variable","payload":"` + strings.Repeat("x", workflowInputLimit) + `"}`
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/workflow/input", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Host = s.listener.Addr().String()
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+s.Code())
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || !response.Close {
		t.Fatal("oversized command retained its connection")
	}
	if records := readWorkflowAudit(t, s, "").Records; len(records) != 1 || records[0].Decision != "rejected" || s.workflow != nil {
		t.Fatal("oversized request reached scheduler or lost its audit")
	}
}

func TestWorkflowAuditInterleavedAttempts(t *testing.T) {
	if app.Lite {
		t.Skip("Standard audit")
	}
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.ID = "private-target"
	graph.Nodes = append(graph.Nodes, automation.GraphNode{ID: "private-script", Script: `trigger = read("/private-reading")`, Next: graph.Entry})
	graph.Entry = "private-script"
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	account := monitorAccount{ID: "edge-relay", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Write: []string{"web:last_event"}}
	data, err := json.Marshal([]monitorAccount{account})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("configure audit account")
	}
	const event = `{"node_id":"graph.private-target","event_id":"private-event","payload":{"private-reading":"private-text"}}`
	post := func(body string, want int) {
		r := workflowInputRequest(s, body)
		r.Header.Set("Authorization", "Bearer "+account.Code)
		r.Header.Set("X-Workflow-Reason", "private-header")
		auditRequest(t, s, r, want)
	}
	post(event, 200)
	post(event, 409)
	post(`{"node_id":"graph.private-target","event_id":"private-failure"}`, 422)
	graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: &graph, Payload: json.RawMessage("{}")}, 200)
	graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: &graph, Payload: json.RawMessage(`{"private-reading":"private-value"}`)}, 200)
	message := mqttclient.WorkflowMessage{ID: "private-mqtt", AccountID: "private-id", GraphID: graph.ID, Payload: []byte(`{"private-reading":"private-data"}`)}
	if !errors.Is(s.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowNode) {
		t.Fatal("accepted unknown account")
	}
	message.AccountID = account.ID
	if err = s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal("rejected permitted graph")
	}
	if !errors.Is(s.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowDuplicate) {
		t.Fatal("accepted redelivery")
	}
	r := workflowRequest(s, http.MethodPost, `{"operation":"private-command","node_id":"private-name"}`)
	auditRequest(t, s, r, 400)
	records := readWorkflowAudit(t, s, "").Records
	if len(records) != 10 || records[0].Operation != "action" || records[0].Decision != "rejected" || records[3].Role != "unknown" || records[3].Account != "" || records[3].Decision != "denied" || records[9].Operation != "save" {
		t.Fatal("missing operation or refusal")
	}
	if records[4].Decision != "valid" || records[5].Decision != "invalid" || records[5].Status != 200 || records[5].State != "" {
		t.Fatal("isolated simulation treated as an execution")
	}
	runs := readWorkflowAudit(t, s, graph.ID).Records
	if len(runs) != 5 || len(readWorkflowAudit(t, s, "absent").Records) != 0 {
		t.Fatal("wrong graph scope")
	}
	for index, want := range []string{"not_run", "succeeded", "failed", "not_run", "succeeded"} {
		item := runs[index]
		if item.State != want || item.Account != account.ID || item.Role != "integration" || item.GraphSlot != 1 || item.Revision != 1 || (item.Origin == "mqtt") != (index < 2) {
			t.Fatal("execution joined to the wrong attempt", index)
		}
		if index > 0 && item.Sequence >= runs[index-1].Sequence {
			t.Fatal("attempt IDs reused")
		}
		if want == "not_run" && (item.Reason != "duplicate" || item.Scripts != 0 || item.Action != "") {
			t.Fatal("redelivery inherited original script")
		}
		if want == "succeeded" && (item.Action != "set_variable" || item.Scripts != 1) {
			t.Fatal("script or action missing")
		}
	}
	if runs[2].Reason != "script" || runs[2].Scripts != 1 || runs[2].Status != 422 {
		t.Fatal("missing script failure")
	}
	if summary := s.workflow.Metrics(); summary.Runs != 3 || summary.NotRun != 2 {
		t.Fatal("audit altered scheduler counters")
	}
}

func TestWorkflowAuditDebounce(t *testing.T) {
	if app.Lite {
		t.Skip("Standard audit")
	}
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	graph := workflowScheduleExample()
	graph.DebounceMS = 60000
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	r := workflowInputRequest(s, `{"node_id":"graph.sensor","event_id":"first","payload":{"trigger":"first"}}`)
	auditRequest(t, s, r, 202)
	if item := readWorkflowAudit(t, s, graph.ID).Records[0]; item.State != "pending" || item.Decision != "accepted" {
		t.Fatal("HTTP acceptance is not execution")
	}
	msg := mqttclient.WorkflowMessage{GraphID: graph.ID, ID: "next", Payload: []byte(`{"trigger":"next"}`)}
	if err := s.mqttWorkflowInput(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	items := readWorkflowAudit(t, s, graph.ID).Records
	if len(items) != 2 || items[0].Role != "unbound" || items[0].State != "pending" || items[1].Reason != "superseded" {
		t.Fatal("incorrect debounce replacement evidence")
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if len(workflow.Advance(t.Context(), time.Now().Add(2*time.Minute), s.executeWorkflow)) != 1 {
		t.Fatal("pending action did not drain")
	}
	final := readWorkflowAudit(t, s, graph.ID).Records
	if len(final) != 2 || final[0].Sequence != items[0].Sequence || final[0].State != "succeeded" || final[1].State != "not_run" {
		t.Fatal("debounce completion was duplicated")
	}
}

func TestWorkflowAuditVariableAndRecordingPermissions(t *testing.T) {
	if app.Lite {
		t.Skip("Standard audit")
	}
	s := testEditor(t)
	code := rand.Text()
	s.accounts = []monitorAccount{{ID: "relay", Role: "integration", Code: code, Write: []string{"web:last_event"}}, {ID: code, Role: "integration", Code: rand.Text(), Write: []string{"web:last_event"}}}
	for _, id := range []string{s.Code(), code, "prefix" + code} {
		if s.newAuditRequest("http", "trigger", "integration", &monitorAccount{Role: "integration", ID: id}).Account != "" {
			t.Fatal("login code echoed as account ID")
		}
	}
	r := workflowRequest(s, http.MethodPost, `{"operation":"set","namespace":"web","key":"last_event","type":"string","value":"private-value","ttl_seconds":60}`)
	r.URL.Path = "/api/variables"
	r.Header.Set("Authorization", "Bearer "+code)
	auditRequest(t, s, r, 200)
	r = workflowRequest(s, http.MethodPost, `{"source":"private-source"}`)
	r.URL.Path = "/api/recording/trigger"
	r.Header.Set("Authorization", "Bearer "+code)
	auditRequest(t, s, r, 403)
	input := config.MQTTVariableInput{ID: "private-binding", Namespace: "web", Key: "last_event", Type: "string", TTLSeconds: 60}
	message := mqttclient.WorkflowMessage{Variable: &input, VariableScope: "private-topic", AccountID: "relay", ID: "private-msg", Payload: []byte(`"private-data"`)}
	if err := s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowDuplicate) {
		t.Fatal("accepted repeated direct write")
	}
	message.AccountID = "private-id"
	if !errors.Is(s.mqttWorkflowInput(t.Context(), message), automation.ErrVariablePermission) {
		t.Fatal("accepted unknown binding")
	}
	message.AccountID = code
	message.ID = "private-failure"
	message.Payload = []byte("42")
	if !errors.Is(s.mqttWorkflowInput(t.Context(), message), errWorkflowActionFailed) {
		t.Fatal("accepted invalid type")
	}
	items := readWorkflowAudit(t, s, "").Records
	if len(items) != 6 || items[0].Account != "" || items[0].State != "failed" || items[1].Decision != "denied" || items[2].Reason != "duplicate" || items[3].State != "succeeded" || items[3].Account != "relay" || items[3].Action != "set_variable" {
		t.Fatal("wrong direct write result")
	}
	if items[4].Operation != "recording_trigger" || items[4].Decision != "denied" || items[5].Operation != "variable_write" || items[5].Decision != "ok" || items[5].State != "" {
		t.Fatal("wrong direct operation result")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(s.mqttWorkflowInput(ctx, message), context.Canceled) || readWorkflowAudit(t, s, "").Records[0].Decision != "interrupted" {
		t.Fatal("canceled delivery lost its decision")
	}
}

func TestWorkflowAuditHealthRetentionAndClose(t *testing.T) {
	if app.Lite {
		t.Skip("Standard audit")
	}
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	s.snapshot = func() status.Snapshot { return status.Snapshot{Running: true} }
	health := func() string {
		r := workflowRequest(s, http.MethodGet, "")
		r.URL.Path = "/api/health"
		return auditRequest(t, s, r, 200)
	}
	before := health()
	appendAttempt := func() { s.workflowAudit.add(s.newAuditRequest("manual", "trigger", "editor", nil)) }
	for range workflowAuditLimit + 5 {
		appendAttempt()
	}
	view := readWorkflowAudit(t, s, "")
	if len(view.Records) != workflowAuditLimit || view.Overwritten != 5 || view.Records[workflowAuditLimit-1].Sequence != 6 || view.Records[0].Sequence != workflowAuditLimit+5 {
		t.Fatal("overflow or ordering error")
	}
	if allocs := testing.AllocsPerRun(100, appendAttempt); allocs != 0 {
		t.Fatal("warm append allocations", allocs)
	}
	if health() != before || s.workflow != nil || s.workflowGraphs != nil {
		t.Fatal("audit altered service health or started scheduler")
	}
	expired := s.workflowAudit.snapshot(time.Now().Add(workflowAuditTTL))
	if len(expired.Records) != 0 || expired.Expired != workflowAuditLimit || s.workflowAudit.entries != nil {
		t.Fatal("expired references retained")
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for range 64 {
				appendAttempt()
				s.workflowAuditView("")
			}
		})
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	group.Wait()
	appendAttempt()
	if s.workflowAudit.entries != nil || len(s.workflowAuditView("").Records) != 0 {
		t.Fatal("late result revived closed log")
	}
}

func BenchmarkWorkflowAuditAppend(b *testing.B) {
	s := &Server{accounts: []monitorAccount{{Role: "integration", ID: "relay", Code: rand.Text()}}}
	add := func() { s.workflowAudit.add(s.newAuditRequest("mqtt", "trigger", "integration", &s.accounts[0])) }
	for range workflowAuditLimit {
		add()
	}
	b.ReportAllocs()
	for b.Loop() {
		add()
	}
}
