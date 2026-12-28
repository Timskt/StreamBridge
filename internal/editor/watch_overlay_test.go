//go:build !lite && !liteweb

package editor

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestWatchedConfigRebindsExistingVariable(t *testing.T) {
	assets := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", assets)
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "")
	probe := filepath.Join(assets, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho ' V..... libx264'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	asset := filepath.Join(assets, "value.json")
	if err := os.WriteFile(asset, []byte(`{"value":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := testEditor(t)
	response := variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","namespace":"business","key":"count","type":"number","value":42,"ttl_seconds":60}`)
	if response.Code != http.StatusOK {
		t.Fatalf("set variable: %d", response.Code)
	}
	cfg := historyLocalConfig(t)
	data := &config.OverlayData{Field: "value", Variable: "web:count"}
	cfg.Filters = []config.Filter{{ID: "hud", Layers: []config.FilterLayer{{Type: "text", File: "value.json", Data: data}}}}
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	initial, err := config.Load(s.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, initial, "test", app.Options{WatchPath: s.path, Serve: s.Run})
	}()
	waitFor := func(expected string) {
		t.Helper()
		deadline := time.NewTimer(6 * time.Second)
		defer deadline.Stop()
		for {
			if got, err := os.ReadFile(asset); err == nil && string(got) == expected {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("gateway stopped: %v", err)
			case <-deadline.C:
				t.Fatalf("asset did not reach %s", expected)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	waitFor(`{"value":null}`)
	data.Variable = "business:count"
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(`{"value":42}`)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("editor or file watcher failed to stop")
	}
}
