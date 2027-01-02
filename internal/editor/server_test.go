package editor

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

func testEditor(t *testing.T) *Server {
	t.Helper()
	server, err := Listen(filepath.Join(t.TempDir(), "gateway.local.yaml"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return server
}

func TestAutomaticWebPortAvoidsRTSPListener(t *testing.T) {
	server := testEditor(t)
	first := server.listener.Addr().(*net.TCPAddr)
	code := server.Code()
	if err := server.AvoidRTSPPort(fmt.Sprintf("0.0.0.0:%d", first.Port)); err != nil {
		t.Fatal(err)
	}
	replacement := server.listener
	second := replacement.Addr().(*net.TCPAddr)
	if second.Port == first.Port || !second.IP.Equal(first.IP) || code != server.Code() {
		t.Fatal("expected a different Web port on the same interface with the same code")
	}
	rtsp, err := net.ListenTCP("tcp4", first)
	if err != nil {
		t.Fatal(err)
	}
	defer rtsp.Close()
	if err := server.AvoidRTSPPort(first.String()); err != nil || server.listener != replacement {
		t.Fatal("a non-conflicting Web listener must be retained", err)
	}
}

func TestDigitalViewScriptIsServedByEmbeddedEditor(t *testing.T) {
	server := testEditor(t)
	request := httptest.NewRequest(http.MethodGet, server.Address()+"/digital-view.js", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("digital-view.js returned %d with %q", response.Code, response.Header().Get("Content-Type"))
	}
	for _, marker := range []string{"function renderDigitalView()", "request('director'", "不会调用 ONVIF"} {
		if !strings.Contains(response.Body.String(), marker) {
			t.Fatalf("embedded digital view bundle did not contain %q", marker)
		}
	}
}

func TestReadOnlyEditorCodeIsGetOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	server, err := ListenWithCodesAt(path, "127.0.0.1:0", "editor-code-test", "viewer-code-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })

	request := func(method, endpoint, code string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, server.Address()+endpoint, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+code)
		req.Header.Set("Origin", server.Address())
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}

	viewer := request(http.MethodGet, "/api/config", "viewer-code-test", nil)
	if viewer.Code != http.StatusOK || viewer.Header().Get("X-StreamBridge-Role") != "read_only" {
		t.Fatalf("read-only config returned %d with role %q", viewer.Code, viewer.Header().Get("X-StreamBridge-Role"))
	}
	if strings.Contains(viewer.Body.String(), "viewer-code-test") || strings.Contains(viewer.Body.String(), "editor-code-test") {
		t.Fatal("editor credentials were reflected in a read-only response")
	}

	for _, endpoint := range []string{"/api/save", "/api/reload", "/api/recording/trigger"} {
		response := request(http.MethodPost, endpoint, "viewer-code-test", []byte("{}"))
		if response.Code != http.StatusForbidden {
			t.Errorf("read-only POST %s returned %d, want 403", endpoint, response.Code)
		}
	}
	if response := request(http.MethodGet, "/api/export", "viewer-code-test", nil); response.Code != http.StatusForbidden {
		t.Fatalf("read-only GET /api/export returned %d, want 403", response.Code)
	}
	if response := request(http.MethodGet, "/api/config", "editor-code-test", nil); response.Code != http.StatusOK || response.Header().Get("X-StreamBridge-Role") != "editor" {
		t.Fatalf("editor config returned %d with role %q", response.Code, response.Header().Get("X-StreamBridge-Role"))
	}
	if response := request(http.MethodGet, "/api/config", "wrong-code-test", nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid code returned %d, want 401", response.Code)
	}
}

func TestReadOnlyEditorCodesMustBeValidAndDistinct(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	for _, readOnlyCode := range []string{"short", "editor-code-test"} {
		if server, err := ListenWithCodesAt(path, "127.0.0.1:0", "editor-code-test", readOnlyCode); err == nil {
			server.Close()
			t.Fatalf("accepted invalid read-only code %q", readOnlyCode)
		}
	}
}

func TestWorkflowScriptIsServedByEmbeddedEditor(t *testing.T) {
	server := testEditor(t)
	request := httptest.NewRequest(http.MethodGet, server.Address()+"/workflow.js", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("workflow.js returned %d with %q", response.Code, response.Header().Get("Content-Type"))
	}
	for _, marker := range []string{"renderWorkflow()", "workflowRequest", "受控动作"} {
		if !strings.Contains(response.Body.String(), marker) {
			t.Fatalf("embedded workflow bundle did not contain %q", marker)
		}
	}
}

func localRequest(s *Server, path string, data []byte) *http.Request {
	method := http.MethodGet
	if data != nil {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, s.Address()+path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+s.Code())
	req.Header.Set("Origin", s.Address())
	req.Header.Set("Content-Type", "application/json")
	return req
}

// historyEditor starts the normal gateway wiring with one enabled history
// source and one source without a history cache. No RTSP client is connected,
// so successful API responses contain an empty, real history index.
func historyEditor(t *testing.T) *Server {
	t.Helper()
	s := testEditor(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`rtsp_listen: %s
log_level: error
sources:
  - id: history
    url: rtsp://127.0.0.1:1/history
    on_demand: true
    history:
      enabled: true
      seconds: 30
      max_mib: 1
      max_frames: 16
    rtsp_outputs:
      - path: /history
        username: viewer
        password: local-pass
  - id: plain
    url: rtsp://127.0.0.1:1/plain
    on_demand: true
    max_sessions: 1
    rtsp_outputs:
      - path: /plain
        username: viewer
        password: local-pass
`, address)
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, cfg, "source-history-api-test", app.Options{Serve: func(ctx context.Context, gateway *app.Gateway) error {
			s.gateway = gateway
			close(ready)
			<-ctx.Done()
			return nil
		}})
	}()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("source history gateway startup failed: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("source history gateway startup timed out")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("source history gateway shutdown failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("source history gateway did not stop")
		}
	})
	return s
}

func TestConfigApplicationStatusTracksApplyAndRestart(t *testing.T) {
	s := historyEditor(t)
	running, ok := s.gateway.ConfigSnapshot()
	if !ok {
		t.Fatal("running configuration is unavailable")
	}
	raw, err := yaml.Marshal(running)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	readStatus := func(want string, restart bool) document {
		t.Helper()
		var got document
		if err := json.Unmarshal(api(t, s, "config", nil, http.StatusOK), &got); err != nil {
			t.Fatal(err)
		}
		if got.Application != want || got.RestartRequired != restart {
			live, _ := s.gateway.ConfigSnapshot()
			disk, _ := config.Load(s.path)
			t.Fatalf("application status=%q restart=%t, want %q/%t, changes=%v", got.Application, got.RestartRequired, want, restart, previewConfig(live, *disk).Changes)
		}
		return got
	}
	current := readStatus("applied", false)
	raw, err = os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := config.ParseTemplate(raw)
	if err != nil {
		t.Fatal(err)
	}
	next.LogLevel = "info"
	hot, err := yaml.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.save(hot, current.Revision); err != nil {
		t.Fatal(err)
	}
	pending := readStatus("pending", false)
	api(t, s, "reload", &document{Revision: pending.Revision}, http.StatusOK)
	current = readStatus("applied", false)
	next, err = config.ParseTemplate(hot)
	if err != nil {
		t.Fatal(err)
	}
	next.RTSPListen = "127.0.0.1:0"
	restart, err := yaml.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.save(restart, current.Revision); err != nil {
		t.Fatal(err)
	}
	readStatus("restart", true)
}

func TestEditorCredentialsStayWithReorderedOutputsAndVirtualChannels(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		SIP:           config.SIPConfig{ListenAddress: "127.0.0.1:5060", AdvertisedIP: "127.0.0.1", RTPPortMin: 30000, RTPPortMax: 30100},
		MQTTClients: []config.MQTTConfig{
			{Broker: "mqtts://first.invalid:8883", ClientID: "first", Username: "u-first-secret", Password: "p-first-secret"},
			{Broker: "mqtts://second.invalid:8883", ClientID: "second", Username: "u-second-secret", Password: "p-second-secret"},
		},
		Sources: []config.Source{exampleSource("camera")},
	}
	cfg.Sources[0].Targets = append(cfg.Sources[0].Targets, config.Platform{
		ID: "out-two", Server: "127.0.0.2:5061", ServerID: "server-two", Domain: "test",
		DeviceID: "device-two", ChannelID: "channel-two", Username: "u-main-two", Password: "p-main-two",
	})
	cfg.Sources[0].VirtualChannels = []config.VirtualChannel{
		{ID: "detail", X: 0, Y: 0, Width: 320, Height: 240, Targets: []config.Platform{{
			ID: "virtual-one", Server: "127.0.0.3:5061", ServerID: "server-v1", Domain: "test",
			DeviceID: "device-v1", ChannelID: "channel-v1", Username: "u-virtual-one", Password: "p-virtual-one",
		}}},
		{ID: "wide", X: 0, Y: 0, Width: 640, Height: 360, Targets: []config.Platform{{
			ID: "virtual-two", Server: "127.0.0.4:5061", ServerID: "server-v2", Domain: "test",
			DeviceID: "device-v2", ChannelID: "channel-v2", Username: "u-virtual-two", Password: "p-virtual-two",
		}}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var doc document
	data := api(t, s, "config", nil, http.StatusOK)
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"u-first-secret", "p-first-secret", "u-second-secret", "p-second-secret", "u-main-two", "p-main-two", "u-virtual-one", "p-virtual-one", "u-virtual-two", "p-virtual-two"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("config response exposed a stored credential")
		}
	}
	doc.Config.MQTTClients[0], doc.Config.MQTTClients[1] = doc.Config.MQTTClients[1], doc.Config.MQTTClients[0]
	doc.Config.Sources[0].Targets[0], doc.Config.Sources[0].Targets[1] = doc.Config.Sources[0].Targets[1], doc.Config.Sources[0].Targets[0]
	doc.Config.Sources[0].VirtualChannels[0], doc.Config.Sources[0].VirtualChannels[1] = doc.Config.Sources[0].VirtualChannels[1], doc.Config.Sources[0].VirtualChannels[0]
	api(t, s, "save", &doc, http.StatusOK)
	savedRaw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := config.ParseTemplate(savedRaw)
	if err != nil {
		t.Fatal(err)
	}
	if saved.MQTTClients[0].ClientID != "second" || saved.MQTTClients[0].Password != "p-second-secret" || saved.MQTTClients[1].ClientID != "first" || saved.MQTTClients[1].Password != "p-first-secret" {
		t.Fatal("reordering MQTT clients crossed credentials")
	}
	if saved.Sources[0].Targets[0].DeviceID != "device-two" || saved.Sources[0].Targets[0].Password != "p-main-two" || saved.Sources[0].Targets[1].DeviceID != "camera" || !config.IsReference(saved.Sources[0].Targets[1].Password) {
		t.Fatal("reordering GB targets crossed credentials")
	}
	if saved.Sources[0].VirtualChannels[0].ID != "wide" || saved.Sources[0].VirtualChannels[0].Targets[0].DeviceID != "device-v2" || saved.Sources[0].VirtualChannels[0].Targets[0].Password != "p-virtual-two" || saved.Sources[0].VirtualChannels[1].ID != "detail" || saved.Sources[0].VirtualChannels[1].Targets[0].Password != "p-virtual-one" {
		t.Fatal("reordering virtual channels crossed credentials")
	}
}

func sourceHistoryResponse(t *testing.T, s *Server, path string, want int) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, path, nil))
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("source history %s returned %d, want %d: %s", path, w.Code, want, w.Body.String())
	}
	return w.Body.Bytes()
}

func TestSourceHistoryEndpointReturnsMetadataAndRejectsDisabledSource(t *testing.T) {
	s := historyEditor(t)
	body := sourceHistoryResponse(t, s, "/api/source-history?source=history&seconds=1", http.StatusOK)
	var result struct {
		Source  string             `json:"source"`
		Seconds int                `json:"seconds"`
		Frames  []app.HistoryFrame `json:"frames"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if result.Source != "history" || result.Seconds != 1 || result.Frames == nil || len(result.Frames) != 0 || !bytes.Contains(body, []byte(`"offset_seconds":0`)) {
		t.Fatalf("unexpected source history response: %+v", result)
	}
	if bytes.Contains(body, []byte("payload")) {
		t.Fatalf("source history endpoint exposed encoded payload: %s", body)
	}
	sourceHistoryResponse(t, s, "/api/source-history?source=plain&seconds=1", http.StatusNotFound)
}

func TestSourceHistoryEndpointValidatesSecondsBounds(t *testing.T) {
	s := historyEditor(t)
	if body := sourceHistoryResponse(t, s, "/api/source-history?source=history", http.StatusOK); !bytes.Contains(body, []byte(`"seconds":10`)) {
		t.Fatalf("default history window was not reported: %s", body)
	}
	for _, seconds := range []string{"1", "3600"} {
		sourceHistoryResponse(t, s, "/api/source-history?source=history&seconds="+seconds, http.StatusOK)
	}
	for _, seconds := range []string{"0", "3601", "-1", "invalid"} {
		sourceHistoryResponse(t, s, "/api/source-history?source=history&seconds="+seconds, http.StatusBadRequest)
	}
	for _, offset := range []string{"-1", "3601", "invalid"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/source-history?source=history&seconds=1&offset_seconds="+offset, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid history offset %q returned %d", offset, w.Code)
		}
	}
}

func TestSourceHistoryEndpointEnforcesAuthenticationHostAndOrigin(t *testing.T) {
	s := historyEditor(t)
	path := "/api/source-history?source=history&seconds=1"
	request := localRequest(s, path, nil)
	request.Header.Del("Authorization")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("source history without authorization returned %d", response.Code)
	}

	request = localRequest(s, path, nil)
	request.Host = "203.0.113.10:" + fmt.Sprint(s.listener.Addr().(*net.TCPAddr).Port)
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("source history with foreign Host returned %d", response.Code)
	}

	request = localRequest(s, path, nil)
	request.Header.Set("Origin", "http://attacker.example")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("source history with foreign Origin returned %d", response.Code)
	}
}

func TestSourceHistoryReplayEndpointIsBoundedAndAuthenticated(t *testing.T) {
	s := historyEditor(t)
	path := "/api/source-history/replay?source=history&seconds=1"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, path, nil))
	if w.Code != http.StatusNoContent || w.Header().Get("Content-Type") != "video/mpeg" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("empty history replay returned %d headers=%v body=%q", w.Code, w.Header(), w.Body.String())
	}
	for _, format := range []string{"preview", "mjpeg"} {
		w = httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/source-history/replay?source=history&seconds=1&format="+format, nil))
		if w.Code != http.StatusNoContent {
			t.Fatalf("empty history %s preview returned %d", format, w.Code)
		}
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/source-history/replay?source=history&seconds=1&format=unknown", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown history replay format returned %d", w.Code)
	}
	request := localRequest(s, path, nil)
	request.Header.Del("Authorization")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, request)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated replay returned %d", w.Code)
	}
	request = localRequest(s, path, nil)
	request.Host = "203.0.113.10:" + fmt.Sprint(s.listener.Addr().(*net.TCPAddr).Port)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, request)
	if w.Code != http.StatusForbidden {
		t.Fatalf("replay with foreign Host returned %d", w.Code)
	}
	request = localRequest(s, path, nil)
	request.Header.Set("Origin", "http://attacker.example")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, request)
	if w.Code != http.StatusForbidden {
		t.Fatalf("replay with foreign Origin returned %d", w.Code)
	}
	s.replayMu.Lock()
	w = httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, path, nil))
	s.replayMu.Unlock()
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("concurrent replay was not rejected with a retry hint: %d headers=%v", w.Code, w.Header())
	}
	for _, seconds := range []string{"0", "3601", "bad"} {
		w = httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/source-history/replay?source=history&seconds="+seconds, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid replay seconds %q returned %d", seconds, w.Code)
		}
	}
	for _, offset := range []string{"-1", "3601", "bad"} {
		w = httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/source-history/replay?source=history&seconds=1&offset_seconds="+offset, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid replay offset %q returned %d", offset, w.Code)
		}
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/source-history/replay?source=plain&seconds=1", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled source replay returned %d", w.Code)
	}
}

func api(t *testing.T, s *Server, path string, doc *document, want int) []byte {
	t.Helper()
	var body []byte
	if doc != nil {
		var err error
		body, err = json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/"+path, body))
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: got status %d, want %d and no-store, response=%s", path, w.Code, want, w.Body.String())
	}
	for _, secret := range []string{s.Code(), "hidden-", "resolved-"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s disclosed confidential data", path)
		}
	}
	return w.Body.Bytes()
}

func current(t *testing.T, s *Server) document {
	t.Helper()
	var d document
	if err := json.Unmarshal(api(t, s, "config", nil, 200), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func exampleSource(id string) config.Source {
	return config.Source{ID: id, URL: "${CAMERA_URL}", Targets: []config.Platform{{ID: "out", Server: "127.0.0.1:5061", ServerID: "server", Domain: "test", DeviceID: id, ChannelID: id, Username: "${GB_USER}", Password: "${GB_PASSWORD}"}}}
}

func TestEditRawTemplateAndKeepCredentialsOnDelete(t *testing.T) {
	s := testEditor(t)
	t.Setenv("GB_USER", "resolved-user")
	t.Setenv("GB_PASSWORD", "resolved-password")
	a, b := exampleSource("a"), exampleSource("b")
	a.URL = "rtsp://hidden-a.invalid/stream"
	b.URL = "rtsp://hidden-b.invalid:${RTSP_PORT}/stream"
	b.ONVIF = config.ONVIFConfig{Endpoint: "https://camera.invalid/device", Username: "hidden-control", Password: "hidden-onvif"}
	b.Targets = append(b.Targets, b.Targets[0])
	b.Targets[0].Password = "hidden-unused"
	b.Targets[1].ID = "second"
	b.Targets[1].DeviceID = "other"
	b.Targets[1].ChannelID = "other"
	b.Targets[1].Password = "hidden-correct"
	before := config.Config{SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{a, b}}
	raw, err := yaml.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	if len(d.Config.Sources) != 2 || len(d.Config.Sources[1].ONVIF.Stored) != 2 || d.Config.Sources[1].Targets[1].Username != "${GB_USER}" {
		t.Fatal("missing masked fields or literal environment reference")
	}
	api(t, s, "validate", &d, 200)
	d.Config.Sources = d.Config.Sources[1:]
	src := &d.Config.Sources[0]
	src.ID = "renamed"
	src.Targets = src.Targets[1:]
	src.Targets[0].ID = "renamed-target"
	src.OnDemand = true
	src.QueueMaxMS = 200
	src.PSMuxRateKbps = 64000
	out := api(t, s, "export", &d, 200)
	if !bytes.Contains(out, []byte("${CAMERA_1_RTSP_URL}")) || !bytes.Contains(out, []byte("${GB_USER}")) || !bytes.Contains(out, []byte("${CAMERA_1_GB_1_PASSWORD}")) || !bytes.Contains(out, []byte("${CAMERA_1_ONVIF_USERNAME}")) {
		t.Fatal("export missing environment references")
	}
	check, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(raw, check) {
		t.Fatal("validation or export modified disk")
	}
	api(t, s, "save", &d, 200)
	saved, revision, err := s.read()
	if err != nil || revision == d.Revision || len(saved.Sources) != 1 {
		t.Fatal("unexpected saved document")
	}
	got := saved.Sources[0]
	if got.URL != b.URL || got.ONVIF != b.ONVIF || len(got.Targets) != 1 || got.Targets[0].Password != "hidden-correct" || got.Targets[0].Username != "${GB_USER}" || !got.OnDemand || got.QueueMaxMS != 200 || got.PSMuxRateKbps != 64000 {
		t.Fatal("saved source lost its identity, credentials or settings")
	}
	api(t, s, "save", &d, 409)
	d = current(t, s)
	d.Config.Sources[0].ONVIF = &onvifView{}
	d.Config.Sources[0].Targets[0].Password = "${GB_PASSWORD}"
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || saved.Sources[0].ONVIF != (config.ONVIFConfig{}) || saved.Sources[0].Targets[0].Password != "${GB_PASSWORD}" {
		t.Fatal("failed to drop ONVIF or replace GB credentials")
	}
}

func TestEditorNewFileAndConcurrentRevision(t *testing.T) {
	s := testEditor(t)
	d := current(t, s)
	if d.Revision != "new" || d.Config.SIP.ListenAddress != "127.0.0.1:5060" {
		t.Fatal("unsafe new listener default")
	}
	d.Config.Sources = mask(config.Config{Sources: []config.Source{exampleSource("a"), exampleSource("b")}}, "").Config.Sources
	for i := range d.Config.Sources {
		src := &d.Config.Sources[i]
		src.Key = ""
		src.Targets[0].Key = ""
	}
	api(t, s, "save", &d, 200)
	info, err := os.Stat(s.path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("new config is not private")
	}
	d = current(t, s)
	d.Config.Sources[1].Targets[0].Key = "1/1"
	api(t, s, "save", &d, 400)
	d = current(t, s)
	d.Config.Sources[1].Targets[0].RegistrationID = "a"
	api(t, s, "save", &d, 400)
	d = current(t, s)
	d.Config.Sources[0].QueueSize = 1025
	api(t, s, "validate", &d, 400)
	d.Config.Sources[0].QueueSize = 32
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, localRequest(s, "/api/save", body))
			codes <- w.Code
		})
	}
	group.Wait()
	first, second := <-codes, <-codes
	if (first != 200 || second != 409) && (first != 409 || second != 200) {
		t.Fatalf("concurrent save statuses %d and %d", first, second)
	}
	d = current(t, s)
	if err := os.WriteFile(s.path, []byte("# changed externally\nsources: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	api(t, s, "save", &d, 409)
	files, err := os.ReadDir(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{filepath.Base(s.path): true, filepath.Base(s.historyPath()): true, filepath.Base(s.historyKeyPath()): true}
	for _, file := range files {
		if !allowed[file.Name()] {
			t.Fatalf("unexpected staging file left behind: %s", file.Name())
		}
	}
}

func TestSRTURLsAreMaskedPreservedAndExportedAsEnvironmentReferences(t *testing.T) {
	s := testEditor(t)
	firstURL := "srt://127.0.0.1:9001?passphrase=private-srt-secret-one"
	secondURL := "srt://127.0.0.1:9002?passphrase=private-srt-secret-two"
	cfg := config.Config{
		LogLevel: "info",
		Sources: []config.Source{{
			ID: "camera", URL: "rtsp://camera.invalid/live",
			SRTOutputs: []config.SRTOutput{{URL: firstURL}, {URL: secondURL}},
		}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	encoded, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("private-srt-secret")) || len(d.Config.Sources[0].SRTOutputs[0].Stored) != 1 {
		t.Fatal("SRT URL or its passphrase reached the editor")
	}
	api(t, s, "validate", &d, 200)
	export := api(t, s, "export", &d, 200)
	if bytes.Contains(export, []byte("private-srt-secret")) || !bytes.Contains(export, []byte("${CAMERA_1_SRT_OUTPUT_1_URL}")) {
		t.Fatal("export leaked the SRT passphrase or omitted the stable environment placeholder")
	}
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || len(saved.Sources[0].SRTOutputs) != 2 || saved.Sources[0].SRTOutputs[0].URL != firstURL || saved.Sources[0].SRTOutputs[1].URL != secondURL {
		t.Fatal("blank masked SRT URL did not preserve the stored value", err)
	}

	d = current(t, s)
	d.Config.Sources[0].SRTOutputs[0].Clear = []string{"url"}
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || len(saved.Sources[0].SRTOutputs) != 1 || saved.Sources[0].SRTOutputs[0].URL != secondURL {
		t.Fatal("explicitly cleared SRT URL was not removed safely", err)
	}
}

func TestWHIPURLsAreMaskedPreservedAndExportedAsEnvironmentReferences(t *testing.T) {
	s := testEditor(t)
	endpoint := "https://whip.invalid/ingest?token=private-whip-token"
	cfg := config.Config{
		LogLevel:   "info",
		RTSPListen: "127.0.0.1:8554",
		Sources: []config.Source{{ID: "camera", URL: "rtsp://camera.invalid/live",
			RTSPOutputs: []config.RTSPOutput{{Path: "/live/cam", Username: "viewer", Password: "local-test-password"}},
			WHIPOutputs: []config.WHIPOutput{{URL: endpoint}},
		}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	encoded, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("private-whip-token")) || len(d.Config.Sources[0].WHIPOutputs[0].Stored) != 1 {
		t.Fatal("WHIP URL token reached the editor")
	}
	api(t, s, "validate", &d, 200)
	export := api(t, s, "export", &d, 200)
	if bytes.Contains(export, []byte("private-whip-token")) || !bytes.Contains(export, []byte("${CAMERA_1_WHIP_OUTPUT_1_URL}")) {
		t.Fatal("WHIP export leaked token or omitted environment placeholder")
	}
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || saved.Sources[0].WHIPOutputs[0].URL != endpoint {
		t.Fatal("blank masked WHIP URL did not preserve stored endpoint", err)
	}
	d = current(t, s)
	d.Config.Sources[0].WHIPOutputs[0].Clear = []string{"url"}
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || len(saved.Sources[0].WHIPOutputs) != 0 {
		t.Fatal("explicitly cleared WHIP URL was not removed", err)
	}
}

func TestFilterMaxWorkersSurvivesEditorRoundTrip(t *testing.T) {
	s := testEditor(t)
	d := current(t, s)
	d.Config.Sources = mask(config.Config{LogLevel: "info", Sources: []config.Source{exampleSource("camera")}}, "").Config.Sources
	d.Config.Sources[0].Key = ""
	d.Config.Sources[0].Targets[0].Key = ""
	d.Config.FilterMaxWorkers = 2
	d.Config.FilterCPULimitPercent = 101
	api(t, s, "validate", &d, 400)
	d.Config.FilterCPULimitPercent = 85
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || saved.FilterMaxWorkers != 2 || saved.FilterCPULimitPercent != 85 {
		t.Fatal("filter concurrency setting was not saved", err)
	}
}

func TestGlobalRuntimeResourceLimitsSurviveEditorRoundTrip(t *testing.T) {
	s := testEditor(t)
	d := current(t, s)
	d.Config.Sources = mask(config.Config{LogLevel: "info", Sources: []config.Source{exampleSource("camera")}}, "").Config.Sources
	d.Config.Sources[0].Key = ""
	d.Config.Sources[0].Targets[0].Key = ""
	d.Config.MemoryLimitMiB = 128
	d.Config.MaxProcs = 2
	var preview configPreview
	if err := json.Unmarshal(api(t, s, "preview", &d, 200), &preview); err != nil {
		t.Fatal(err)
	}
	if !preview.Restart {
		t.Fatal("runtime limit changes must be marked as requiring restart")
	}
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || saved.MemoryLimitMiB != 128 || saved.MaxProcs != 2 {
		t.Fatal("runtime limits did not survive editor save", err)
	}
	reloaded := current(t, s)
	if reloaded.Config.MemoryLimitMiB != 128 || reloaded.Config.MaxProcs != 2 {
		t.Fatal("runtime limits were not returned after saving")
	}
}

func TestWebhookEndpointTokenIsMaskedPreservedAndClearable(t *testing.T) {
	s := testEditor(t)
	endpoint := "https://alerts.invalid/hook?token=webhook-endpoint-private-token"
	cfg := config.Config{
		LogLevel:   "info",
		RTSPListen: "127.0.0.1:8554",
		Webhook:    config.WebhookConfig{Endpoint: endpoint, Secret: "webhook-signature-secret", TimeoutSeconds: 5, QueueSize: 64},
		Sources: []config.Source{{
			ID: "camera", URL: "rtsp://camera.invalid/live",
			RTSPOutputs: []config.RTSPOutput{{Path: "/live", Username: "viewer", Password: "local-password"}},
		}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	encoded, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("webhook-endpoint-private-token")) || bytes.Contains(encoded, []byte("webhook-signature-secret")) || len(d.Config.Webhook.Stored) != 2 {
		t.Fatal("webhook endpoint token or signature secret reached the editor")
	}
	api(t, s, "validate", &d, 200)
	export := api(t, s, "export", &d, 200)
	if bytes.Contains(export, []byte("webhook-endpoint-private-token")) || !bytes.Contains(export, []byte("${WEBHOOK_ENDPOINT}")) {
		t.Fatal("webhook endpoint export leaked its token or omitted the environment placeholder")
	}
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || saved.Webhook.Endpoint != endpoint {
		t.Fatal("blank masked webhook endpoint did not preserve the stored URL", err)
	}

	d = current(t, s)
	d.Config.Webhook.Clear = []string{"endpoint"}
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || saved.Webhook.Endpoint != "" || saved.Webhook.Secret != "webhook-signature-secret" {
		t.Fatal("explicitly cleared webhook endpoint was not removed", err)
	}
	d = current(t, s)
	d.Config.Webhook.Clear = []string{"secret"}
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || saved.Webhook.Endpoint != "" || saved.Webhook.Secret != "" {
		t.Fatal("explicitly cleared webhook signature secret was not removed", err)
	}
}

func TestStatusIncludesQualityAdvisoriesAndRecordingSnapshot(t *testing.T) {
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	s.snapshot = func() status.Snapshot {
		return status.Snapshot{Running: true, Sources: []status.Source{{
			ID: "camera-main", State: "streaming", Video: status.Video{Codec: "H265", Profile: 2, Depth: 10, Width: 3840, Height: 2160, GOP: 200}, Flow: status.Flow{FPS: 25},
			Targets: []status.Target{{ID: "filtered", DeviceID: "device", State: "registered", Filter: "denoise", FilterFPS: 20, Sessions: 1, Flow: status.Flow{FPS: 4, ConnectedSeconds: 20}}},
		}}}
	}
	body := api(t, s, "status", nil, 200)
	var result struct {
		Quality map[string][]struct {
			Code string `json:"code"`
		} `json:"quality"`
		Sources          []status.Source                `json:"sources"`
		Recordings       map[string]app.RecordingStatus `json:"recordings"`
		RecordingEnabled bool                           `json:"recording_enabled"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	items := result.Quality["camera-main"]
	if len(items) != 2 || items[0].Code != "browser_codec" || items[1].Code != "long_gop" || result.Sources[0].Targets[0].FilterFPS != 20 || result.Recordings != nil || result.RecordingEnabled != !app.Lite {
		t.Fatalf("unexpected advisory/status response %+v", result)
	}
}

func TestRecordingSettingsRoundTripAndExportAsEnvironmentReference(t *testing.T) {
	s := testEditor(t)
	input := exampleSource("camera")
	input.Recording = config.RecordingConfig{
		Directory: "/var/lib/streambridge/recordings", LoopSegmentSeconds: 60,
		PreEventSeconds: 30, PostEventSeconds: 30, RingMaxMiB: 64, MaxMiB: 1024, MaxFiles: 64, RetentionHours: 168,
	}
	raw, err := yaml.Marshal(config.Config{LogLevel: "info", SIP: config.SIPConfig{ListenAddress: "127.0.0.1:5060", AdvertisedIP: "127.0.0.1", RTPPortMin: 30000, RTPPortMax: 30100}, Sources: []config.Source{input}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	if d.Config.Sources[0].Recording == nil || *d.Config.Sources[0].Recording != input.Recording {
		t.Fatalf("recording config was not loaded: %+v", d.Config.Sources[0].Recording)
	}
	d.Config.Sources[0].Recording.PostEventSeconds = 45
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || saved.Sources[0].Recording.PostEventSeconds != 45 {
		t.Fatal("recording settings did not survive an edit", err)
	}
	d = current(t, s)
	export := api(t, s, "export", &d, 200)
	if bytes.Contains(export, []byte("/var/lib/streambridge/recordings")) || !bytes.Contains(export, []byte("${CAMERA_1_RECORDING_DIR}")) {
		t.Fatal("recording export did not preserve a safe directory environment reference")
	}
}

func TestEditorPreviewContainsOnlyPathsAndRestartFlag(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{exampleSource("camera")}}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	d.Config.Sources[0].QueueSize = 32
	d.Config.Sources[0].Targets[0].ID = "changed"
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/preview", body))
	if w.Code != 200 {
		t.Fatalf("preview status %d: %s", w.Code, w.Body.String())
	}
	var preview struct {
		Changes []struct{ Path, Kind string }
		Restart bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Restart {
		t.Fatal("ordinary source and target edits require no restart")
	}
	seenQueue, seenTarget := false, false
	for _, change := range preview.Changes {
		if strings.Contains(change.Path, "queue_size") {
			seenQueue = true
		}
		if strings.Contains(change.Path, "targets") && strings.Contains(change.Path, "id") {
			seenTarget = true
		}
	}
	if !seenQueue || !seenTarget {
		t.Fatalf("missing change paths: %+v", preview.Changes)
	}
	if strings.Contains(w.Body.String(), "resolved-password") || strings.Contains(w.Body.String(), "hidden-") {
		t.Fatal("preview exposed credentials")
	}
}

func TestConfigPreviewMarksRecorderAndWebhookChangesAsRestartRequired(t *testing.T) {
	base := config.Config{
		SIP:      config.SIPConfig{ListenAddress: "127.0.0.1:5060", AdvertisedIP: "127.0.0.1", RTPPortMin: 30000, RTPPortMax: 30100},
		LogLevel: "info",
		Sources: []config.Source{{
			ID: "camera", URL: "rtsp://camera.invalid/live", Recording: config.RecordingConfig{Directory: "/recordings", LoopSegmentSeconds: 60, MaxMiB: 10, MaxFiles: 5},
			Targets: []config.Platform{{ID: "platform", Server: "127.0.0.1:5061", ServerID: "server", Domain: "domain", DeviceID: "device", ChannelID: "channel", Username: "user", Password: "secret", RegisterExpires: 3600, KeepaliveSeconds: 60}},
		}},
	}
	next := base
	next.Sources = append([]config.Source(nil), base.Sources...)
	next.Sources[0].Recording.PostEventSeconds = 10
	if !previewConfig(base, next).Restart {
		t.Fatal("recording change was reported as hot-reloadable")
	}
	next = base
	next.Webhook = config.WebhookConfig{Endpoint: "https://alerts.invalid/hook", Secret: "secret", TimeoutSeconds: 5, QueueSize: 64}
	if !previewConfig(base, next).Restart {
		t.Fatal("webhook change was reported as hot-reloadable")
	}
}

func TestMQTTAndWebhookPausePreviewRequiresRestart(t *testing.T) {
	mqtt := config.MQTTConfig{Broker: "tcp://127.0.0.1:1883", ClientID: "local"}
	hook := config.WebhookConfig{Endpoint: "http://127.0.0.1:8080/hook"}
	for _, test := range []struct {
		active, paused config.Config
		path           string
	}{
		{config.Config{MQTT: mqtt}, config.Config{MQTT: config.MQTTConfig{Broker: mqtt.Broker, ClientID: mqtt.ClientID, Disabled: true}}, "mqtt.disabled"},
		{config.Config{Webhook: hook}, config.Config{Webhook: config.WebhookConfig{Endpoint: hook.Endpoint, Disabled: true}}, "webhook.disabled"},
	} {
		for _, result := range []configPreview{previewConfig(test.active, test.paused), previewConfig(test.paused, test.active)} {
			if !result.Restart || len(result.Changes) != 1 || result.Changes[0].Path != test.path {
				t.Fatalf("%s: wrong restart preview: %+v", test.path, result)
			}
		}
	}
}

func TestEditorAccessAndInputChecks(t *testing.T) {
	s := testEditor(t)
	if !strings.HasPrefix(s.Address(), "http://127.0.0.1:") || s.Code() == "" {
		t.Fatal("expected authenticated loopback listener")
	}
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		code   int
	}{
		{"authorization", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"host", func(r *http.Request) { r.Host = "other.invalid" }, 403},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") }, 403},
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		{"type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 403},
	} {
		r := localRequest(s, "/api/save", []byte("{}"))
		tc.change(r)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s: got %d", tc.name, w.Code)
		}
	}
	for _, data := range []string{`{"extra":true}`, `{} {}`} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/save", []byte(data)))
		if w.Code != 400 {
			t.Errorf("bad JSON got %d", w.Code)
		}
	}
	s.snapshot = func() status.Snapshot { return status.Snapshot{Running: true} }
	if !bytes.Contains(api(t, s, "status", nil, 200), []byte(`"running":true`)) {
		t.Fatal("missing live snapshot")
	}
	statusBody := api(t, s, "status", nil, 200)
	if bytes.Contains(statusBody, []byte(`"filter_enabled":true`)) == app.LiteWeb {
		t.Fatal("workbench build capabilities are inconsistent")
	}
	for _, bad := range []string{"unknown: hidden-unknown", "sources: []\n---\nsources: []", "sources: [{onvif: {endpoint: 'http://hidden-login@example.invalid/device'}}]"} {
		if err := os.WriteFile(s.path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		api(t, s, "config", nil, 400)
	}
}

func TestVirtualChannelsEndpointReturnsSourceCatalogCapabilities(t *testing.T) {
	s := testEditor(t)
	s.snapshot = func() status.Snapshot {
		return status.Snapshot{Sources: []status.Source{{ID: "camera", VirtualChannels: []status.VirtualChannel{{ID: "detail", ChannelID: "channel-detail", Width: 320, Height: 180, Active: true}}}}}
	}
	body := api(t, s, "virtual-channels", nil, http.StatusOK)
	var result struct {
		Sources []struct {
			Source       string                  `json:"source"`
			Channels     []status.VirtualChannel `json:"channels"`
			Capabilities map[string]bool         `json:"capabilities"`
		} `json:"sources"`
		GB          bool   `json:"gb_catalog"`
		Independent bool   `json:"independent_targets"`
		Note        string `json:"note"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Sources) != 1 || result.Sources[0].Source != "camera" || len(result.Sources[0].Channels) != 1 || result.Sources[0].Channels[0].ChannelID != "channel-detail" {
		t.Fatalf("unexpected virtual channel catalog: %+v", result)
	}
	if result.GB || result.Independent || result.Sources[0].Capabilities["independent_gb_catalog"] || result.Note == "" {
		t.Fatalf("virtual catalog falsely advertised independent GB support: %+v", result)
	}
}

func TestVirtualChannelsEndpointReportsConfiguredGBTarget(t *testing.T) {
	s := testEditor(t)
	s.snapshot = func() status.Snapshot {
		return status.Snapshot{Sources: []status.Source{
			{ID: "camera", VirtualChannels: []status.VirtualChannel{{ID: "detail", ChannelID: "channel-detail"}}},
			{ID: "camera#detail", Targets: []status.Target{{ID: "gb-detail", State: "registered"}}},
		}}
	}
	body := api(t, s, "virtual-channels", nil, http.StatusOK)
	if !bytes.Contains(body, []byte("\"gb_catalog\":true")) || !bytes.Contains(body, []byte("\"independent_targets\":true")) || !bytes.Contains(body, []byte("gb-detail")) {
		t.Fatalf("configured virtual GB target was not reported: %s", body)
	}
}

func TestVirtualChannelsEndpointAssociatesSharedAndIndependentTargetsPerChannel(t *testing.T) {
	s := testEditor(t)
	s.snapshot = func() status.Snapshot {
		return status.Snapshot{Sources: []status.Source{
			{ID: "camera", VirtualChannels: []status.VirtualChannel{
				{ID: "detail", ChannelID: "channel-detail", Recording: true},
				{ID: "wide", ChannelID: "channel-wide"},
			}, Targets: []status.Target{{ID: "shared-registration", VirtualChannels: []string{"detail"}}}},
			{ID: "camera#wide", Targets: []status.Target{{ID: "wide-registration"}}},
			{ID: "other-camera", VirtualChannels: []status.VirtualChannel{{ID: "crop", ChannelID: "other-crop"}}},
		}}
	}
	body := api(t, s, "virtual-channels", nil, http.StatusOK)
	var result struct {
		Sources []struct {
			Source       string                  `json:"source"`
			Channels     []status.VirtualChannel `json:"channels"`
			Capabilities map[string]bool         `json:"capabilities"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Sources) != 2 {
		t.Fatalf("unexpected source catalog: %+v", result.Sources)
	}
	camera := result.Sources[0]
	if !camera.Capabilities["independent_targets"] || camera.Capabilities["independent_recording"] == app.Lite {
		t.Fatalf("configured features missing from source capabilities: %+v", camera.Capabilities)
	}
	if len(camera.Channels) != 2 || len(camera.Channels[0].Targets) != 1 || camera.Channels[0].Targets[0].ID != "shared-registration" || !camera.Channels[0].Recording {
		t.Fatalf("shared target or recording state not associated with detail channel: %+v", camera.Channels)
	}
	if len(camera.Channels[1].Targets) != 1 || camera.Channels[1].Targets[0].ID != "wide-registration" {
		t.Fatalf("independent target not associated with wide channel: %+v", camera.Channels[1])
	}
	other := result.Sources[1]
	if other.Capabilities["independent_targets"] || other.Capabilities["independent_recording"] {
		t.Fatalf("capabilities leaked across source rows: %+v", other.Capabilities)
	}
}

func TestVirtualChannelsEndpointKeepsSharedSnapshotImmutable(t *testing.T) {
	s := testEditor(t)
	monitor := status.NewMonitor(time.Now(), 5, nil)
	monitor.Record(time.Now(), status.Snapshot{Running: true, Sources: []status.Source{
		{ID: "camera", VirtualChannels: []status.VirtualChannel{{ID: "detail"}},
			Targets: []status.Target{{ID: "shared-target", VirtualChannels: []string{"detail"}}}},
		{ID: "camera#detail", Targets: []status.Target{{ID: "dedicated-target"}}},
	}})
	s.snapshot = monitor.Current
	// Every route below reads the very same published sample. The catalog must
	// build its own target list, including when a second viewer reads it.
	for range 4 {
		body := api(t, s, "virtual-channels", nil, http.StatusOK)
		for _, target := range []string{"shared-target", "dedicated-target"} {
			if bytes.Count(body, []byte(target)) != 1 {
				t.Fatalf("target %q appears more or less than once in %s", target, body)
			}
		}
	}
	var readers sync.WaitGroup
	for range 12 {
		readers.Go(func() {
			response := httptest.NewRecorder()
			s.ServeHTTP(response, localRequest(s, "/api/virtual-channels", nil))
			if response.Code != http.StatusOK {
				t.Errorf("catalog status = %d", response.Code)
			}
		})
		readers.Go(func() {
			if targets := monitor.Diagnostics().Samples[0].Sources[0].VirtualChannels[0].Targets; len(targets) != 0 {
				t.Errorf("virtual channel catalog mutated diagnostics: %+v", targets)
			}
		})
	}
	readers.Wait()
	if targets := monitor.Current().Sources[0].VirtualChannels[0].Targets; len(targets) != 0 {
		t.Fatalf("virtual channel catalog mutated the monitor snapshot: %+v", targets)
	}
}

func TestSolutionBundleExportIsBoundedAndRedacted(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{exampleSource("camera")}, MQTTClients: []config.MQTTConfig{{Broker: "mqtt://broker.invalid", ClientID: "edge", Username: "user", Password: "secret"}}}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	body := api(t, s, "bundle/export", nil, http.StatusOK)
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil || len(archive.File) != 2 {
		t.Fatalf("invalid solution bundle: err=%v files=%d", err, len(archive.File))
	}
	for _, file := range archive.File {
		reader, readErr := file.Open()
		if readErr != nil {
			t.Fatal(readErr)
		}
		content, readErr := io.ReadAll(reader)
		_ = reader.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if bytes.Contains(content, []byte("secret")) || bytes.Contains(content, []byte("mqtt://broker.invalid")) {
			t.Fatal("solution bundle leaked credentials")
		}
	}
}

func TestSecureSchemeUsesHTTPSOrigin(t *testing.T) {
	s := testEditor(t)
	s.SetSecureScheme(true)
	if !strings.HasPrefix(s.Address(), "https://127.0.0.1:") {
		t.Fatalf("secure editor address = %s", s.Address())
	}
	req := httptest.NewRequest(http.MethodGet, s.Address()+"/", nil)
	req.Host = strings.TrimPrefix(s.Address(), "https://")
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Origin", s.Address())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTPS-origin page returned %d", w.Code)
	}
	req.Header.Set("Origin", "http://"+req.Host)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("HTTP origin on TLS request returned %d", w.Code)
	}
}

func TestWildcardListenerAllowsOnlyItsLocalAddresses(t *testing.T) {
	server, err := ListenWithCodeAt(filepath.Join(t.TempDir(), "gateway.local.yaml"), "0.0.0.0:0", "local-test-code")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	addresses := server.Addresses()
	if len(addresses) == 0 || strings.Contains(addresses[0], "0.0.0.0") {
		t.Fatal("wildcard listener did not expose usable local URLs")
	}
	for _, address := range addresses {
		req := httptest.NewRequest(http.MethodGet, address+"/api/status", nil)
		req.Host = strings.TrimPrefix(address, "http://")
		req.Header.Set("Origin", address)
		req.Header.Set("Authorization", "Bearer "+server.Code())
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("local address %s rejected with %d", address, w.Code)
		}
	}
	for _, host := range []string{"203.0.113.9", "attacker.example", "127.0.0.1:1"} {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
		req.Host = host
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("unassigned Host %q received %d", host, w.Code)
		}
	}
	address := addresses[0]
	req := httptest.NewRequest(http.MethodGet, address+"/", nil)
	req.Host = strings.TrimPrefix(address, "http://")
	req.Header.Set("Origin", "http://attacker.example")
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin request received %d", w.Code)
	}
}

func TestWildcardListenerServesOverTCP(t *testing.T) {
	server, err := ListenWithCodeAt(filepath.Join(t.TempDir(), "gateway.local.yaml"), "0.0.0.0:0", "local-test-code")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, nil) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run editor listener: %v", err)
		}
		_ = server.Close()
	}()

	port := server.listener.Addr().(*net.TCPAddr).Port
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	page, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	page.Body.Close()
	if page.StatusCode != http.StatusOK {
		t.Fatalf("wildcard listener page returned %d", page.StatusCode)
	}
	status, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/status", port))
	if err != nil {
		t.Fatal(err)
	}
	status.Body.Close()
	if status.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wildcard listener status returned %d without a login code", status.StatusCode)
	}
}

func TestRuntimeEndpointsRequireAuthenticatedGateway(t *testing.T) {
	t.Setenv("STREAMBRIDGE_FFMPEG", "missing-test-ffmpeg")
	s := testEditor(t)
	for _, path := range []string{"health", "metrics", "diagnostics", "preview", "preview?format=mjpeg&source=demo", "reload"} {
		r := localRequest(s, "/api/"+path, nil)
		r.Header.Del("Authorization")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s available without authorization", path)
		}
	}
	api(t, s, "preview", &document{Revision: "new"}, 400)
	api(t, s, "reload", &document{Revision: "new"}, 400)
	monitor := status.NewMonitor(time.Now(), 5, nil)
	s.gateway = &app.Gateway{Monitor: monitor}
	s.snapshot = monitor.Current
	monitor.Record(time.Now(), status.Snapshot{Running: true, Sources: []status.Source{{ID: "demo", State: "idle"}}})
	api(t, s, "health", nil, 200)
	api(t, s, "preview?source=missing", nil, 409)
	api(t, s, "preview?format=mjpeg&source=missing", nil, 409)
	monitor.Record(time.Now(), status.Snapshot{Running: true, Sources: []status.Source{{ID: "demo", State: "retrying"}}})
	api(t, s, "health", nil, 503)
	if !bytes.Contains(api(t, s, "metrics", nil, 200), []byte("streambridge_healthy 0")) {
		t.Fatal("health mismatch")
	}
	var report status.Diagnostics
	if err := json.Unmarshal(api(t, s, "diagnostics", nil, 200), &report); err != nil || len(report.Samples) != 2 || len(report.Incident) != 2 {
		t.Fatal("missing diagnostics", err)
	}
	api(t, s, "reload", &document{Revision: "outdated"}, 409)
}

func TestLiveMJPEGWithoutFFmpegReleasesReservation(t *testing.T) {
	t.Setenv("STREAMBRIDGE_FFMPEG", "missing-test-ffmpeg")
	s := historyEditor(t)
	const endpoint = "preview?format=mjpeg&source=plain"
	for range 2 {
		api(t, s, endpoint, nil, http.StatusServiceUnavailable)
	}
	if s.previewSlots.snapshot() != (decoderStatus{}) {
		t.Fatal("failed preview occupied a decoder slot")
	}
	sub, ok := s.gateway.ReservePreview("plain")
	if !ok {
		t.Fatal("failed preview occupied the source reservation")
	}
	defer sub.Stop()
	api(t, s, endpoint, nil, http.StatusConflict)
}

func TestHealthEndpointIncludesOperationalSummary(t *testing.T) {
	s := testEditor(t)
	monitor := status.NewMonitor(time.Now().Add(-12*time.Second), 5, nil)
	s.gateway = &app.Gateway{Monitor: monitor}
	s.snapshot = monitor.Current
	monitor.Record(time.Now(), status.Snapshot{Running: true, UptimeSeconds: 12, Sources: []status.Source{{
		ID: "camera", State: "streaming", Flow: status.Flow{VideoFrames: 42}, LastFrameSeconds: 0,
		Targets: []status.Target{{ID: "platform", State: "registered", Sessions: 1, ExpiresIn: 120}},
	}}})
	var result struct {
		Healthy     bool  `json:"healthy"`
		Running     bool  `json:"running"`
		HealthScore int   `json:"health_score"`
		Uptime      int64 `json:"uptime_seconds"`
		Sources     []struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			VideoFrames uint64 `json:"video_frames"`
			Targets     []struct {
				ID       string `json:"id"`
				State    string `json:"state"`
				Sessions int    `json:"sessions"`
			} `json:"targets"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(api(t, s, "health", nil, http.StatusOK), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Healthy || !result.Running || result.HealthScore != 100 || result.Uptime < 11 || len(result.Sources) != 1 {
		t.Fatalf("health summary missing: %+v", result)
	}
	source := result.Sources[0]
	if source.ID != "camera" || source.State != "streaming" || source.VideoFrames != 42 || len(source.Targets) != 1 || source.Targets[0].State != "registered" {
		t.Fatalf("health source summary missing: %+v", source)
	}
}

func TestHealthEndpointHandlesMissingSnapshot(t *testing.T) {
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	body := api(t, s, "health", nil, http.StatusServiceUnavailable)
	if !bytes.Contains(body, []byte(`"health_score":0`)) {
		t.Fatalf("missing snapshot health response lacked zero score: %s", body)
	}
}

func TestMediaScheduleAndCompositeRoundTrip(t *testing.T) {
	s := testEditor(t)
	camera := exampleSource("input1")
	window := config.Schedule{TimeZone: "Asia/Shanghai", Start: "22:00", End: "07:00", Days: []string{"mon", "sun"}}
	camera.Targets[0].Schedule = &window
	camera.Targets[0].MediaIPs = []string{"192.0.2.41", "192.0.2.42"}
	camera.Targets[0].RegistrationID = "aor"
	grid := config.Source{ID: "grid", Composite: &config.Composite{Sources: []string{"input1", "input2"}},
		RTSPOutputs: []config.RTSPOutput{{Path: "/grid", Username: "${VIEWER}", Password: "${VIEWER_PASS}"}}}
	cfg := config.Config{
		SIP:     config.SIPConfig{AdvertisedIP: "127.0.0.1"},
		Sources: []config.Source{camera, {ID: "input2", URL: "${CAMERA_B}"}, grid},
		Filters: []config.Filter{{ID: "title", Scenes: []config.FilterScene{{Schedule: window, Layers: []config.FilterLayer{{Type: "clock"}}}}}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	defaults := cfg.WithDefaults()
	d.Config.SIP = defaults.SIP
	d.Config.Sources[0].Targets[0].Name = "updated"
	var diff configPreview
	if err := json.Unmarshal(api(t, s, "preview", &d, 200), &diff); err != nil || diff.Restart || len(diff.Changes) != 1 || diff.Changes[0].Path != "sources[0].targets[0].name" {
		t.Fatalf("incorrect change preview: %+v %v", diff, err)
	}
	var exported config.Config
	if err := yaml.Unmarshal(api(t, s, "export", &d, 200), &exported); err != nil || exported.Sources[2].URL != "" || exported.ValidateTemplate() != nil {
		t.Fatal("invalid composite template", err)
	}
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	camera.Targets[0].Name = "updated"
	if !reflect.DeepEqual(saved.Sources[0].Targets, camera.Targets) || !reflect.DeepEqual(saved.Sources[2].Composite, grid.Composite) || !reflect.DeepEqual(saved.Filters, cfg.Filters) {
		t.Fatal("saving a name change altered media routing, registration, schedule, scenes or composition")
	}
}

func TestEditorRedactsInactiveWebhookAndMQTT(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{exampleSource("camera")},
		Webhook:     config.WebhookConfig{Secret: "hidden-inactive-webhook"},
		MQTT:        config.MQTTConfig{Broker: "wss://broker.invalid/mqtt?key=hidden-query", ClientID: "edge", Username: "hidden-user", Password: "hidden-value"},
		MQTTClients: []config.MQTTConfig{{Broker: "mqtt://secondary.invalid", ClientID: "secondary", Username: "secondary-user", Password: "secondary-secret"}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	if len(d.Config.MQTT.Stored) != 3 {
		t.Fatal("expected masked MQTT settings")
	}
	if len(d.Config.MQTTClients) != 1 || d.Config.MQTTClients[0].Broker != "" || d.Config.MQTTClients[0].Username != "" || d.Config.MQTTClients[0].Password != "" || bytes.Contains(api(t, s, "config", nil, 200), []byte("secondary-secret")) {
		t.Fatal("secondary MQTT client credentials were returned to the editor")
	}
	export := api(t, s, "export", &d, 200)
	for _, ref := range []string{"MQTT_BROKER", "MQTT_USERNAME", "MQTT_PASSWORD", "WEBHOOK_SECRET"} {
		if !bytes.Contains(export, []byte("$"+"{"+ref+"}")) {
			t.Fatalf("missing reference %s", ref)
		}
	}
	api(t, s, "save", &d, 200)
	saved, _, err := s.read()
	if err != nil || !reflect.DeepEqual(saved.MQTT, cfg.MQTT) || !reflect.DeepEqual(saved.MQTTClients, cfg.MQTTClients) {
		t.Fatalf("masked broker changed on save: saved=%+v want=%+v err=%v", saved.MQTTClients, cfg.MQTTClients, err)
	}
	d = current(t, s)
	d.Config.MQTT.Clear = []string{"broker", "username", "password"}
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || !reflect.DeepEqual(saved.MQTT, config.MQTTConfig{ClientID: "edge"}) {
		t.Fatal("explicit MQTT clear failed", err)
	}
}

func writeLoopbackCertificate(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "streambridge loopback test"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(t.TempDir(), "loopback-cert.pem")
	keyFile := filepath.Join(filepath.Dir(certFile), "loopback-key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(mustReadTestFile(t, certFile)) {
		t.Fatal("failed to trust generated loopback certificate")
	}
	return certFile, keyFile, roots
}

func mustReadTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRunTLSLoopbackAuthenticatesOriginAndShutsDown(t *testing.T) {
	certFile, keyFile, roots := writeLoopbackCertificate(t)
	server, err := ListenWithCodeAt(filepath.Join(t.TempDir(), "gateway.local.yaml"), "127.0.0.1:0", "synthetic-tls-code")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	server.SetSecureScheme(true)
	address := "https://" + server.listener.Addr().String()
	if server.Address() != address {
		t.Fatalf("secure URL = %s, want %s", server.Address(), address)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.RunTLS(ctx, nil, certFile, keyFile) }()
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	request := func(origin, code string) (int, error) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, address+"/api/status", nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer "+code)
		response, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer response.Body.Close()
		return response.StatusCode, nil
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		status, requestErr := request(address, "synthetic-tls-code")
		if requestErr == nil && status == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("trusted HTTPS endpoint did not become ready, status=%d error=%v", status, requestErr)
		}
		select {
		case err := <-done:
			t.Fatalf("RunTLS returned before serving: %v", err)
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	status, err := request(address, "wrong-synthetic-code")
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("invalid login code returned %d, error=%v", status, err)
	}
	status, err = request("https://foreign.example", "synthetic-tls-code")
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("foreign HTTPS origin returned %d, error=%v", status, err)
	}
	status, err = request("http://127.0.0.1", "synthetic-tls-code")
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("HTTP origin on TLS listener returned %d, error=%v", status, err)
	}

	client.CloseIdleConnections()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTLS shutdown returned %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("RunTLS did not stop after context cancellation")
	}
	listener, err := net.Listen("tcp4", server.listener.Addr().String())
	if err != nil {
		t.Fatalf("TLS listener remained bound after shutdown: %v", err)
	}
	listener.Close()
}

func TestRunTLSRejectsMismatchedCertificateKey(t *testing.T) {
	certFile, _, _ := writeLoopbackCertificate(t)
	_, mismatchedKey, _ := writeLoopbackCertificate(t)
	server, err := ListenWithCodeAt(filepath.Join(t.TempDir(), "gateway.local.yaml"), "127.0.0.1:0", "synthetic-tls-code")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := server.RunTLS(ctx, nil, certFile, mismatchedKey); err == nil {
		t.Fatal("mismatched TLS certificate and key were accepted")
	}
}

func TestWebhookListDocumentOwnership(t *testing.T) {
	cfg := config.Config{Webhooks: []config.WebhookConfig{{Endpoint: "https://first.invalid/one", Secret: "first-value"}, {Endpoint: "https://second.invalid/two", Secret: "second-value"}}}
	cfg.Sources = []config.Source{{ID: "camera", URL: "rtsp://camera.invalid/live", RTSPOutputs: []config.RTSPOutput{{Path: "/live", Username: "viewer", Password: "example"}}}}
	v := mask(cfg, "revision").Config
	data, err := json.Marshal(v)
	if err != nil || bytes.Contains(data, []byte("https://")) || bytes.Contains(data, []byte("-value")) {
		t.Fatal("receiver details were exposed")
	}
	v.Webhooks[0], v.Webhooks[1] = v.Webhooks[1], v.Webhooks[0]
	saved, err := v.restore(cfg)
	if err != nil || saved.Webhooks[0] != cfg.Webhooks[1] || saved.Webhooks[1] != cfg.Webhooks[0] {
		t.Fatal("reordering exchanged credentials", err)
	}
	template(&saved)
	if !config.IsReference(saved.Webhooks[0].Endpoint) || !config.IsReference(saved.Webhooks[1].Secret) {
		t.Fatal("export failed to mask receivers")
	}
	v.Webhooks[1] = v.Webhooks[0]
	if _, err := v.restore(cfg); err == nil {
		t.Fatal("accepted reused reference")
	}
	v.Webhooks = nil
	if saved, err := v.restore(cfg); err != nil || len(saved.Webhooks) != 2 {
		t.Fatal("older client dropped receivers")
	}
	v.Webhooks = []webhookView{}
	if saved, err := v.restore(cfg); err != nil || len(saved.Webhooks) != 0 {
		t.Fatal("explicit removal failed")
	}
}
