package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestHistoryOwnsRawBytesAndRejectsOversizedSnapshots(t *testing.T) {
	s := testEditor(t)
	raw := []byte("# keep this template\nlog_level: info\n")
	id := s.revision(raw)
	s.remember(id, raw)
	raw[0] = 'x'
	if len(s.history) != 1 || !bytes.HasPrefix(s.history[0].raw, []byte("# keep this template")) {
		t.Fatal("history retained caller-owned bytes")
	}
	s.remember("too-large", make([]byte, (2<<20)+1))
	if len(s.history) != 1 || s.history[0].id != id {
		t.Fatal("oversized snapshot changed retained history")
	}
	for i := range 10 {
		s.remember(strconv.Itoa(i), []byte("entry"))
	}
	if len(s.history) != 8 || s.history[0].id != "9" || s.history[7].id != "2" {
		t.Fatal("history count did not remain bounded")
	}
	item, ok := s.historyRevision("9")
	if !ok {
		t.Fatal("history revision lookup failed")
	}
	item.raw[0] = 'x'
	if string(s.history[0].raw) != "entry" {
		t.Fatal("history lookup exposed retained raw bytes")
	}
}

func historyLocalConfig(t *testing.T) config.Config {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		SIP:           config.SIPConfig{ListenAddress: "127.0.0.1:5060"},
		RTSPListen:    address, LogLevel: "warn",
		Sources: []config.Source{{ID: "camera", URL: "rtsp://127.0.0.1:1/input", OnDemand: true,
			RTSPOutputs: []config.RTSPOutput{{Path: "/camera", Username: "local-test", Password: "synthetic-password"}}}},
	}
}

func historyYAML(t *testing.T, cfg config.Config) []byte {
	t.Helper()
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func seedHistoryRollback(t *testing.T, s *Server, current, previous []byte) document {
	t.Helper()
	if err := os.WriteFile(s.path, current, 0600); err != nil {
		t.Fatal(err)
	}
	s.historyMu.Lock()
	s.remember(s.revision(previous), previous)
	s.historyMu.Unlock()
	return document{Revision: s.revision(current), Restore: s.revision(previous)}
}

func TestRollbackEndpointPreservesTemplateAndReportsSavedState(t *testing.T) {
	s := testEditor(t)
	t.Setenv("HISTORY_CAMERA", "rtsp://hidden-camera.invalid/live")
	t.Setenv("HISTORY_PASSWORD", "resolved-password-must-not-be-written")
	cfg := historyLocalConfig(t)
	cfg.Sources[0].URL = "${HISTORY_CAMERA}"
	cfg.Sources[0].RTSPOutputs[0].Password = "${HISTORY_PASSWORD}"
	newer := historyYAML(t, cfg)
	cfg.LogLevel = "info"
	previous := append([]byte("# preserved raw template\n"), historyYAML(t, cfg)...)
	command := seedHistoryRollback(t, s, newer, previous)
	response := api(t, s, "rollback", &command, http.StatusOK)
	var result struct {
		Revision        string `json:"revision"`
		Saved           bool   `json:"saved"`
		Applied         bool   `json:"applied"`
		RestartRequired bool   `json:"restart_required"`
	}
	if err := json.Unmarshal(response, &result); err != nil || result.Revision != command.Restore || !result.Saved || result.Applied || result.RestartRequired {
		t.Fatalf("rollback status was %+v, %v", result, err)
	}
	restored, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(restored, previous) {
		t.Fatal("rollback changed raw environment placeholders or comments")
	}
	if bytes.Contains(response, []byte("resolved-password-must-not-be-written")) || bytes.Contains(response, []byte("hidden-camera.invalid")) || bytes.Contains(response, []byte("synthetic-password")) {
		t.Fatal("rollback API disclosed credentials")
	}
	if current(t, s).Revision != command.Restore {
		t.Fatal("rollback response revision disagrees with disk")
	}
	sealed, err := os.ReadFile(s.historyPath())
	if err != nil || bytes.Contains(sealed, []byte("HISTORY_CAMERA")) || bytes.Contains(sealed, []byte("resolved-password")) {
		t.Fatal("history persistence exposed the raw or resolved configuration")
	}
}

func TestRollbackEndpointChecksAuthOriginInputAndConflict(t *testing.T) {
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	newer := historyYAML(t, cfg)
	cfg.LogLevel = "info"
	previous := historyYAML(t, cfg)
	command := seedHistoryRollback(t, s, newer, previous)
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"unauthenticated", func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "http://foreign.invalid") }, http.StatusForbidden},
		{"cross-site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"method", func(r *http.Request) { r.Method = http.MethodPut }, http.StatusForbidden},
		{"content type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := localRequest(s, "/api/rollback", body)
			test.change(request)
			response := httptest.NewRecorder()
			s.ServeHTTP(response, request)
			if response.Code != test.want || strings.Contains(response.Body.String(), s.Code()) || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("rollback request returned %d, want %d: %s", response.Code, test.want, response.Body.String())
			}
		})
	}
	for _, malformed := range []string{"{}", "{} {}", `{"revision":"x","restore":"y","credential":"hidden"}`, string(body) + strings.Repeat(" ", 4096)} {
		response := httptest.NewRecorder()
		s.ServeHTTP(response, localRequest(s, "/api/rollback", []byte(malformed)))
		if response.Code != http.StatusBadRequest || strings.Contains(response.Body.String(), "hidden") {
			t.Fatalf("malformed rollback returned %d: %s", response.Code, response.Body.String())
		}
	}
	cfg.LogLevel = "error"
	changed := historyYAML(t, cfg)
	if err := os.WriteFile(s.path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	api(t, s, "rollback", &command, http.StatusConflict)
	command.Revision, command.Restore = s.revision(changed), "missing"
	api(t, s, "rollback", &command, http.StatusNotFound)
	if got, err := os.ReadFile(s.path); err != nil || !bytes.Equal(got, changed) {
		t.Fatal("rejected rollback changed disk")
	}
}

func TestHistoryRejectsPermissiveYAMLInListRestoreAndRollback(t *testing.T) {
	for _, suffix := range []string{"\nunknown_option: hidden-secret\n", "\n---\nlog_level: debug\n", "\nschema_version: 999\n"} {
		t.Run(strconv.Quote(suffix), func(t *testing.T) {
			s := testEditor(t)
			raw := historyYAML(t, historyLocalConfig(t))
			invalid := append(bytes.Clone(raw), []byte(suffix)...)
			command := seedHistoryRollback(t, s, raw, invalid)
			response := api(t, s, "history", nil, http.StatusOK)
			var history struct{ Entries []any }
			if err := json.Unmarshal(response, &history); err != nil || len(history.Entries) != 0 {
				t.Fatalf("history accepted a non-template YAML record: %s, %v", response, err)
			}
			api(t, s, "restore", &command, http.StatusUnprocessableEntity)
			api(t, s, "rollback", &command, http.StatusUnprocessableEntity)
			if got, err := os.ReadFile(s.path); err != nil || !bytes.Equal(got, raw) {
				t.Fatal("invalid history changed disk")
			}
		})
	}
}

func TestHistoryDiffDoesNotRevealSecretValues(t *testing.T) {
	s := testEditor(t)
	old := historyLocalConfig(t)
	old.Sources[0].URL = "rtsp://secret-old.invalid/live"
	old.Sources[0].RTSPOutputs[0].Password = "hidden-old-password"
	current := historyLocalConfig(t)
	current.Sources[0].URL = "rtsp://secret-current.invalid/live"
	current.Sources[0].RTSPOutputs[0].Password = "hidden-current-password"
	oldRaw, currentRaw := historyYAML(t, old), historyYAML(t, current)
	if err := os.WriteFile(s.path, currentRaw, 0600); err != nil {
		t.Fatal(err)
	}
	s.historyMu.Lock()
	s.remember(s.revision(oldRaw), oldRaw)
	s.historyMu.Unlock()
	body := api(t, s, "history", nil, http.StatusOK)
	for _, secret := range []string{"secret-old.invalid", "secret-current.invalid", "hidden-old-password", "hidden-current-password"} {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatalf("configuration diff exposed a secret")
		}
	}
}

func TestRollbackEndpointAppliesHotReloadAndReportsRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(strconv.FormatBool(restart), func(t *testing.T) {
			s := testEditor(t)
			cfg := historyLocalConfig(t)
			newer := historyYAML(t, cfg)
			cfg.LogLevel = "error"
			if restart {
				cfg.SIP.ListenAddress = "127.0.0.1:5062"
			}
			previous := historyYAML(t, cfg)
			command := seedHistoryRollback(t, s, newer, previous)
			stopHistoryGateway(t, s, newer)
			response := api(t, s, "rollback", &command, http.StatusOK)
			var result struct {
				Applied         bool `json:"applied"`
				RestartRequired bool `json:"restart_required"`
			}
			if err := json.Unmarshal(response, &result); err != nil || result.Applied == restart || result.RestartRequired != restart {
				t.Fatalf("rollback runtime status was %+v, %v", result, err)
			}
			if got, err := os.ReadFile(s.path); err != nil || !bytes.Equal(got, previous) {
				t.Fatal("runtime rollback changed the raw template")
			}
		})
	}
}

func TestRollbackRuntimeFailureRestoresPriorDiskRevision(t *testing.T) {
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	newer := historyYAML(t, cfg)
	cfg.LogLevel = "error"
	previous := historyYAML(t, cfg)
	command := seedHistoryRollback(t, s, newer, previous)
	stop := stopHistoryGateway(t, s, newer)
	stop()
	api(t, s, "rollback", &command, http.StatusUnprocessableEntity)
	if got, err := os.ReadFile(s.path); err != nil || !bytes.Equal(got, newer) {
		t.Fatal("failed runtime rollback left the failed revision on disk")
	}
}

func stopHistoryGateway(t *testing.T, s *Server, raw []byte) func() {
	t.Helper()
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, cfg, "test", app.Options{Serve: func(ctx context.Context, gateway *app.Gateway) error {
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
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("history gateway startup timed out")
	}
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("history gateway did not stop")
		}
	})
	t.Cleanup(stop)
	return stop
}
