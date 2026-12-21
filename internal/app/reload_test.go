package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestReloadIsolationAndShutdown(t *testing.T) {
	raw := fmt.Sprintf(`sip: {listen_address: "127.0.0.1:%d"}
log_level: error
sources:
  - id: alpha
    url: rtsp://127.0.0.1:1/input
    on_demand: true
    keyframe_request: auto
    targets:
      - {id: t1, server: "127.0.0.1:1", server_id: local, domain: test, device_id: a, channel_id: a, username: u, password: "${TEST_FAKE_GB}"}
  - id: bravo
    url: rtsp://127.0.0.1:1/other
    on_demand: true
    max_sessions: 1
    targets:
      - {id: t2, server: "127.0.0.1:1", server_id: local, domain: test, device_id: b, channel_id: b, username: u, password: "${TEST_FAKE_GB}"}
`, freePort(t))
	t.Setenv("TEST_FAKE_GB", "simulated-value")
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan *Gateway, 1)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	path := filepath.Join(t.TempDir(), "history.json")
	options := Options{DiagnosticsFile: path, Serve: func(ctx context.Context, g *Gateway) error { ready <- g; <-ctx.Done(); return nil }}
	go func() { done <- RunWithOptions(ctx, cfg, "test", options) }()
	var g *Gateway
	select {
	case err := <-done:
		t.Fatal(err)
	case g = <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("startup timed out")
	}
	alpha, bravo := g.inputs["alpha"], g.inputs["bravo"]
	if alpha.source.KeyframeRequest != "auto" {
		t.Fatal("missing keyframe feedback setting")
	}
	if err := g.Reload([]byte(strings.Replace(raw, "device_id: b", "device_id: a", 1))); err == nil {
		t.Fatal("accepted duplicate device")
	}
	if err := g.Reload([]byte(strings.Replace(raw, "sip: {", "sip: {rtp_port_max: 40400, ", 1))); !errors.Is(err, ErrRestart) {
		t.Fatal("expected restart for global changes", err)
	}
	if err := g.Reload([]byte(raw + "typo: 123\n")); err == nil {
		t.Fatal("accepted an unknown field")
	}
	targetEdit := strings.Replace(raw, "t1,", "updated,", 1)
	if err := g.Reload([]byte(targetEdit)); err != nil {
		t.Fatal(err)
	}
	if g.inputs["alpha"] != alpha || g.inputs["bravo"] != bravo || g.manager.Snapshot().Sources[0].Targets[0].ID != "updated" {
		t.Fatal("target edit disturbed input")
	}
	poll := func(data string) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.reload([]byte(data), true)
	}
	if err := poll(raw); err != nil {
		t.Fatal(err)
	}
	if err := g.Reload([]byte(targetEdit)); err != nil {
		t.Fatal(err)
	}
	if err := poll(raw); err != nil || g.manager.Snapshot().Sources[0].Targets[0].ID != "t1" {
		t.Fatal("watcher missed a rollback between polls", err)
	}
	sub, ok := g.Preview("bravo")
	if !ok {
		t.Fatal("preview missing")
	}
	defer sub.Stop()
	if _, ok := g.Preview("bravo"); ok {
		t.Fatal("preview bypassed session limit")
	}
	changed := []byte(strings.Replace(targetEdit, "/other", "/new", 1))
	if err := g.Reload(changed); err != nil {
		t.Fatal(err)
	}
	if g.inputs["alpha"] != alpha || g.inputs["bravo"] == bravo {
		t.Fatal("wrong source replaced")
	}
	select {
	case _, open := <-sub.C:
		if open {
			t.Fatal("old preview open")
		}
	case <-time.After(time.Second):
		t.Fatal("preview not stopped")
	}
	var clients sync.WaitGroup
	for range 3 {
		clients.Go(func() {
			for range 10 {
				_ = g.Reload([]byte(targetEdit))
				_ = g.Reload(changed)
			}
		})
	}
	cancel()
	clients.Wait()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown timed out")
	}
	if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "simulated-value") || strings.Contains(string(data), "rtsp:") {
		t.Fatal("missing or unsafe diagnostics")
	}
}
