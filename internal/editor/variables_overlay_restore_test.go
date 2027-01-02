//go:build !lite && !liteweb

package editor

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func TestRestoredVariablesRefreshAssetsAndRetireWatcher(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "1")
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho ' V..... libx264'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	for _, name := range []string{"current.json", "expired.json", "other.json", "switched.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{\"value\":777}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := historyLocalConfig(t)
	cfg.Filters = []config.Filter{{ID: "hud", Layers: []config.FilterLayer{
		{Type: "text", File: "current.json", Data: &config.OverlayData{Field: "value", Variable: "web:current"}},
		{Type: "text", File: "other.json", Data: &config.OverlayData{Field: "value", Variable: "camera:current"}},
		{Type: "text", File: "expired.json", Data: &config.OverlayData{Field: "value", Variable: "web:expired"}},
	}}}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.RTSPListen = listener.Addr().String()
	listener.Close()
	parsed, err := config.Parse(historyYAML(t, cfg))
	if err != nil {
		t.Fatal(err)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	snapshot := automation.VariableSnapshot{Revision: 3, Values: []automation.VariableSnapshotEntry{
		{Namespace: variableNamespace, Key: "current", Variable: automation.Variable{VariableValue: automation.VariableValue{Type: automation.VariableNumber, JSON: json.RawMessage("42")}, Revision: 1, ExpiresAt: now.Add(2 * time.Second)}},
		{Namespace: "camera", Key: "current", Variable: automation.Variable{VariableValue: automation.VariableValue{Type: automation.VariableNumber, JSON: json.RawMessage("99")}, Revision: 3, ExpiresAt: now.Add(2 * time.Second)}},
		{Namespace: variableNamespace, Key: "expired", Variable: automation.Variable{VariableValue: automation.VariableValue{Type: automation.VariableNumber, JSON: json.RawMessage("32")}, Revision: 2, ExpiresAt: now.Add(-time.Second)}},
	}}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	s := testEditor(t)
	if err := atomicPrivateWrite(s.path+config.VariableSnapshotSuffix, data); err != nil {
		t.Fatal(err)
	}
	startVariableStore(t, s, *parsed)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan *app.Gateway, 1)
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, parsed, "test", app.Options{Serve: func(ctx context.Context, gateway *app.Gateway) error {
			ready <- gateway
			<-ctx.Done()
			return nil
		}})
	}()
	select {
	case s.gateway = <-ready:
	case err := <-done:
		t.Fatalf("gateway startup: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("gateway startup timeout")
	}
	s.variableRoot = ctx
	defer s.stopVariableOverlayWatcher()
	s.syncVariableOverlays()
	readAsset := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := readAsset("current.json"); got != "{\"value\":42}" {
		t.Fatalf("current variable was not restored into asset: %s", got)
	}
	if got := readAsset("other.json"); got != "{\"value\":99}" {
		t.Fatalf("second namespace was not restored into its own asset: %s", got)
	}
	if got := readAsset("expired.json"); got != "{\"value\":null}" {
		t.Fatalf("expired variable was not cleared from asset: %s", got)
	}
	// Retry a rejected asset destination after it becomes writable. The value
	// should be replayed automatically while its TTL is still live.
	blocked := filepath.Join(dir, "other.json")
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	response := variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","namespace":"camera","key":"current","type":"number","value":86,"ttl_seconds":3}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"files_updated":0`) || !strings.Contains(response.Body.String(), `"error"`) {
		t.Fatalf("blocked overlay did not report partial operation: %d %s", response.Code, response.Body)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if data, err := os.ReadFile(blocked); err == nil && string(data) == `{"value":86}` {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatal("overlay write was not retried")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Rebinding an already populated namespace value must refresh the new
	// file as part of applying the configuration, with no second API write.
	cfg.Filters[0].Layers[1].File = "switched.json"
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	_, revision, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	reloaded := httptest.NewRecorder()
	s.handleDocument(t.Context(), reloaded, "/api/reload", document{Revision: revision})
	if reloaded.Code != http.StatusOK {
		t.Fatalf("reload returned %d: %s", reloaded.Code, reloaded.Body)
	}
	if got := readAsset("switched.json"); got != `{"value":86}` {
		t.Fatalf("active variable did not populate reloaded binding: %s", got)
	}
	s.variableMu.Lock()
	watcher := s.variableDone
	s.variableMu.Unlock()
	if watcher == nil {
		t.Fatal("restored live variable did not start watcher")
	}
	select {
	case <-watcher:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not clear and retire after expiry")
	}
	if got := readAsset("current.json"); got != "{\"value\":null}" {
		t.Fatalf("expired variable remained in asset: %s", got)
	}
	if got := readAsset("switched.json"); got != "{\"value\":null}" {
		t.Fatalf("second namespace retained its expired variable: %s", got)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not stop")
	}
}
