//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/webhook"
)

func readWorkflowConnections(t *testing.T, s *Server, hidden ...string) workflowConnections {
	t.Helper()
	r := workflowRequest(s, http.MethodGet, "")
	r.URL.RawQuery = "view=connections"
	raw := auditRequest(t, s, r, http.StatusOK)
	for _, marker := range append(hidden, s.Code(), "127.0.0.1", "private-", "://", ".streambridge-adapter-", `"alias"`, `"receipt"`) {
		if marker != "" && strings.Contains(raw, marker) {
			t.Fatal("private field in connection snapshot")
		}
	}
	var view workflowConnections
	if json.Unmarshal([]byte(raw), &view) != nil || view.SampledAtMS <= 0 {
		t.Fatal("invalid connection snapshot")
	}
	return view
}

func TestWorkflowConnectionsAccessAndIdle(t *testing.T) {
	s := testEditor(t)
	request := func() *http.Request {
		r := workflowRequest(s, http.MethodGet, "")
		r.URL.RawQuery = "view=connections"
		return r
	}
	auditRequest(t, s, request(), 404)
	s.gateway = &app.Gateway{}
	s.readOnlyCode = rand.Text()
	for _, role := range []string{"integration", "observer", "viewer"} {
		s.accounts = append(s.accounts, monitorAccount{ID: role, Role: role, Code: rand.Text()})
	}
	r := request()
	r.Header.Del("Authorization")
	auditRequest(t, s, r, 401)
	for _, code := range []string{s.readOnlyCode, s.accounts[0].Code, s.accounts[1].Code, s.accounts[2].Code} {
		r = request()
		r.Header.Set("Authorization", "Bearer "+code)
		auditRequest(t, s, r, 403)
	}
	for header, value := range map[string]string{"Origin": "https://foreign.invalid", "Sec-Fetch-Site": "cross-site", "Authorization": "duplicate"} {
		r = request()
		r.Header.Add(header, value)
		auditRequest(t, s, r, 403)
	}
	for _, method := range []string{"POST", "DELETE", "PUT", "HEAD"} {
		r = request()
		r.Method = method
		auditRequest(t, s, r, 405)
	}
	for _, suffix := range []string{"&view=connections", "&path=private-input", "&alias=x", "&graph=x", "&"} {
		r = request()
		r.URL.RawQuery += suffix
		auditRequest(t, s, r, 400)
	}
	r = request()
	r.TransferEncoding = []string{"chunked"}
	auditRequest(t, s, r, 400)
	r = request()
	r.ContentLength = 1
	auditRequest(t, s, r, 400)
	v := readWorkflowConnections(t, s)
	if v.AdapterStatus != "disabled" || len(v.Adapters)+len(v.MQTT)+len(v.Webhooks) != 0 || s.workflow != nil || s.workflowGraphs != nil || s.variableStore != nil || s.workflowAudit.entries != nil {
		t.Fatal("connection reads reached a command, worker or scheduler")
	}
	if !strings.Contains(auditRequest(t, s, workflowRequest(s, http.MethodGet, ""), 200), `"connections_enabled":true`) {
		t.Fatal("live Standard missing capability")
	}
}

func TestWorkflowConnectionsAdapterIsolationAndQuota(t *testing.T) {
	root := adapterTestRoot(t)
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "private-input,private-stale,private-missing,private-bad")
	writeAdapterFixture(t, root, "private-input", adapterFixture(time.Now().UnixMilli()))
	writeAdapterFixture(t, root, "private-stale", adapterFixture(time.Now().Add(-time.Minute).UnixMilli()))
	writeAdapterFixture(t, root, "private-bad", strings.Replace(adapterFixture(time.Now().UnixMilli()), `"last_error":""`, `"last_error":"private-injected"`, 1))
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	s.adapterMonitor = configuredAdapterMonitor()
	r := workflowRequest(s, http.MethodGet, "")
	r.URL.RawQuery = "view=connections"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, r.WithContext(ctx))
	if response.Body.Len() != 0 || !s.adapterMonitor.next.IsZero() {
		t.Fatal("canceled request read adapter files")
	}
	view := readWorkflowConnections(t, s, root)
	if view.AdapterCount != 4 || view.AdapterStatus != "ready" || len(view.Adapters) != 4 {
		t.Fatal("missing declared slots")
	}
	for i, health := range []string{"running", "stale", "unavailable", "unavailable"} {
		row := view.Adapters[i]
		if row["health"] != health || row["slot"] != float64(i+1) || i > 0 && len(row) != 2 {
			t.Fatal("invalid health or slot", i)
		}
	}
	if view.Adapters[0]["counts"].(map[string]any)["received"] != "9223372036854775807" {
		t.Fatal("lost counter precision")
	}
	reader := workflowRequest(s, http.MethodGet, "")
	reader.URL.Path = adapterEndpoint
	auditRequest(t, s, reader, 429)
	s.adapterMonitor.next = time.Time{}
	if !strings.Contains(auditRequest(t, s, reader, 200), "private-input") {
		t.Fatal("legacy adapter identity lost")
	}
	limited := readWorkflowConnections(t, s)
	if limited.AdapterStatus != "limited" || limited.AdapterCount != 4 || len(limited.Adapters) != 0 {
		t.Fatal("duplicate scan bypassed shared quota")
	}
	s.adapterMonitor.mu.Lock()
	busy := readWorkflowConnections(t, s)
	s.adapterMonitor.mu.Unlock()
	if busy.AdapterStatus != "limited" {
		t.Fatal("busy scan was not rejected")
	}
	t.Setenv("STREAMBRIDGE_TELEMETRY_STATUS", "relative")
	s.adapterMonitor = configuredAdapterMonitor()
	if readWorkflowConnections(t, s).AdapterStatus != "unavailable" {
		t.Fatal("directory error hidden")
	}
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "private-invalid,private-invalid")
	s.adapterMonitor = configuredAdapterMonitor()
	if readWorkflowConnections(t, s).AdapterStatus != "invalid_aliases" {
		t.Fatal("alias error hidden")
	}
}

func TestWorkflowConnectionsLiveGatewayAndReload(t *testing.T) {
	s, broker, cfg := variableInputFixture(t)
	root := adapterTestRoot(t)
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "private-device")
	writeAdapterFixture(t, root, "private-device", adapterFixture(time.Now().UnixMilli()))
	var attempts atomic.Int32
	hooks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(http.StatusForbidden)
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer hooks.Close()
	cfg.MQTT.Username, cfg.MQTT.Password = rand.Text(), rand.Text()
	cfg.Webhook = config.WebhookConfig{ID: "private-primary", Disabled: true, Endpoint: hooks.URL}
	cfg.Webhooks = []config.WebhookConfig{{ID: "private-hook", Endpoint: hooks.URL + "/private-path", Secret: rand.Text(), MaxRetries: 1, WorkflowEvents: true}}
	if os.WriteFile(s.path, historyYAML(t, cfg), 0600) != nil {
		t.Fatal("write startup configuration")
	}
	conn, stop := startVariableSubscriber(t, s, broker, "business:hot", "user.line1:reading", "web:report")
	read := func() workflowConnections {
		v := readWorkflowConnections(t, s, cfg.MQTT.Username, cfg.MQTT.Password, cfg.Webhooks[0].Secret, "standby", "meter", root)
		if len(v.MQTT) != 2 || v.MQTT[0].Slot != 0 || v.MQTT[1].Slot != 1 || v.MQTT[1].State != "paused" || len(v.Webhooks) != 2 || v.Webhooks[0].State != "paused" || v.Webhooks[1].Slot != 1 {
			t.Fatal("active and paused slots shifted")
		}
		return v
	}
	initial := read()
	if initial.AdapterStatus != "ready" || initial.AdapterCount != 1 || initial.Webhooks[1].State != "idle" || attempts.Load() != 0 {
		t.Fatal("startup snapshot or unexpected side effect")
	}
	notify := func(sent, failed uint64) workflowHookConnection {
		if _, err := s.gateway.NotifyWorkflow(webhook.WorkflowNotice{Receiver: cfg.Webhooks[0].ID, Graph: "private-graph", Revision: 1, Node: "private-step", Origin: "http", Level: "info"}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(4 * time.Second)
		for {
			snapshot := read()
			h := snapshot.Webhooks[1]
			if h.Sent == sent && h.Failed == failed && snapshot.MQTT[0].State == "ready" {
				return h
			}
			if time.Now().After(deadline) {
				t.Fatal("missing loopback results")
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	failed := notify(0, 1)
	if failed.State != "failed" || failed.Latest == nil || failed.Latest.HTTPStatus != 403 || failed.Retried != 0 {
		t.Fatal("incorrect receiver failure")
	}
	recovered := notify(1, 1)
	if recovered.State != "sent" || recovered.Latest == nil || recovered.Latest.HTTPStatus != 204 || recovered.Latest.Attempts != 2 || recovered.LastFailure == nil || recovered.LastFailure.HTTPStatus != 403 || recovered.Retried != 1 || attempts.Load() != 3 {
		t.Fatal("missing delivery recovery evidence")
	}
	cfg.LogLevel = "info"
	if err := s.gateway.Reload(historyYAML(t, cfg)); err != nil {
		t.Fatal(err)
	}
	cfg.Webhooks[0].Disabled = true
	pending := historyYAML(t, cfg)
	if os.WriteFile(s.path, pending, 0600) != nil || !errors.Is(s.gateway.Reload(pending), app.ErrRestart) {
		t.Fatal("expected saved integration settings to require restart")
	}
	after := read()
	if after.Webhooks[1].State != "sent" || after.Webhooks[1].Sent != 1 || after.MQTT[0].Attempts != 1 || attempts.Load() != 3 {
		t.Fatal("read exposed unapplied settings or reconnected")
	}
	sendVariablePacket(t, conn, "room", `{"event_id":"private-reading","value":17}`)
	waitVariableReadback(t, s, "namespace=user.line1&key=reading", "17")
	stop()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, io.LimitReader(conn, 3)); err != nil || n > 2 {
		t.Fatal("broker socket retained")
	}
}

func TestWorkflowConnectionsHookIssues(t *testing.T) {
	h := webhook.Snapshot{ID: "private-receiver", Pending: 4, Capacity: 4, Backlog: 1, Spooling: true, Sent: 9007199254740993, Recent: []webhook.Delivery{{Outcome: "private-reason", Receipt: "private-receipt"}}}
	current := hookConnection(2, h)
	out, err := json.Marshal(current)
	if err != nil || strings.Contains(string(out), "private-") || !strings.Contains(string(out), `"sent":"9007199254740993"`) || current.State != "full" {
		t.Fatal("unknown reason, receipt or queue projection")
	}
	h.Pending = 0
	if hookConnection(2, h).State != "backlog" {
		t.Fatal("disk pressure hidden")
	}
}

func BenchmarkWorkflowConnections(b *testing.B) {
	s := &Server{gateway: &app.Gateway{}}
	r := httptest.NewRequest(http.MethodGet, "/api/workflow?view=connections", nil)
	b.Run("idle", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			s.connectionSnapshot(r)
		}
	})
	root := adapterTestRoot(b)
	for _, n := range []int{1, adapterLimit} {
		names := make([]string, n)
		for i := range names {
			names[i] = "adapter" + strconv.Itoa(i)
			writeAdapterFixture(b, root, names[i], adapterFixture(time.Now().UnixMilli()))
		}
		b.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", strings.Join(names, ","))
		s.adapterMonitor = configuredAdapterMonitor()
		b.Run("adapters-"+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				s.adapterMonitor.next = time.Time{}
				if got := s.connectionSnapshot(r); len(got.Adapters) != n {
					b.Fatal("invalid fixture")
				}
			}
		})
	}
}
