//go:build !lite && !liteweb

package editor

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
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
	for _, name := range []string{"current.json", "expired.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{\"value\":777}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := historyLocalConfig(t)
	cfg.Filters = []config.Filter{{ID: "hud", Layers: []config.FilterLayer{
		{Type: "text", File: "current.json", Data: &config.OverlayData{Field: "value", Variable: "web:current"}},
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
	snapshot := automation.VariableSnapshot{Revision: 2, Values: []automation.VariableSnapshotEntry{
		{Namespace: variableNamespace, Key: "current", Variable: automation.Variable{VariableValue: automation.VariableValue{Type: automation.VariableNumber, JSON: json.RawMessage("42")}, Revision: 1, ExpiresAt: now.Add(2 * time.Second)}},
		{Namespace: variableNamespace, Key: "expired", Variable: automation.Variable{VariableValue: automation.VariableValue{Type: automation.VariableNumber, JSON: json.RawMessage("32")}, Revision: 2, ExpiresAt: now.Add(-time.Second)}},
	}}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	s := testEditor(t)
	if err := atomicPrivateWrite(s.path+variableSnapshotSuffix, data); err != nil {
		t.Fatal(err)
	}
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
	if got := readAsset("expired.json"); got != "{\"value\":null}" {
		t.Fatalf("expired variable was not cleared from asset: %s", got)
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
