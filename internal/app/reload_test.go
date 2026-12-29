package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"streambridge/internal/config"
	"streambridge/internal/media"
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
`, freeUDPPort(t))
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

func TestGatewayShutdownClosesSRTWorkerAndUnitSubscription(t *testing.T) {
	if Lite {
		t.Skip("SRT outputs are standard-edition only")
	}
	listener, err := gosrt.Listen("srt", "127.0.0.1:0", gosrt.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan gosrt.Conn, 1)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		request, acceptErr := listener.Accept2()
		if acceptErr != nil {
			return
		}
		conn, acceptErr := request.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()
	defer func() {
		listener.Close()
		<-acceptDone
	}()

	ctx, cancel := context.WithCancel(context.Background())
	cfg := &config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", OnDemand: true, RTSPTransport: "tcp",
		ReadTimeoutSecs: 1, IdleTimeoutSecs: 1, QueueSize: 8,
		Reconnect:  config.ReconnectConfig{MinDelay: time.Second, MaxDelay: time.Second, MinSecs: 1, MaxSecs: 1},
		SRTOutputs: []config.SRTOutput{{URL: "srt://" + listener.Addr().String()}},
	}}}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(cfg); err != nil {
		cancel()
		t.Fatal(err)
	}
	input := gateway.inputs["camera"]
	deadline := time.Now().Add(2 * time.Second)
	for !input.source.Fanout.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !input.source.Fanout.UnitsActive() {
		cancel()
		t.Fatal("SRT publisher did not reserve a unit subscription")
	}
	input.source.Fanout.PublishUnit(media.AccessUnit{
		Codec:  media.CodecH264,
		NALUs:  [][]byte{{0x67, 0x42, 0x00, 0x1f}, {0x68, 0xce, 0x06, 0xe2}, {0x65, 0x88, 0x84, 0x00}},
		PTS90k: 90000, DTS90k: 90000, Random: true,
	})
	var connection gosrt.Conn
	select {
	case connection = <-accepted:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("SRT publisher did not connect to the localhost fake receiver")
	}
	defer connection.Close()

	cancel()
	if err := gateway.runManager(cancel); err != nil {
		t.Fatal(err)
	}
	if input.source.Fanout.UnitsActive() {
		t.Fatal("gateway shutdown left an SRT unit subscription active")
	}
}

func TestGatewayStartsAndStopsConfiguredRecorder(t *testing.T) {
	if Lite {
		t.Skip("recording is standard-edition only")
	}
	dir := filepath.Join(t.TempDir(), "recordings")
	ctx, cancel := context.WithCancel(context.Background())
	cfg := &config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", OnDemand: true, RTSPTransport: "tcp",
		ReadTimeoutSecs: 1, IdleTimeoutSecs: 1, QueueSize: 16,
		Reconnect: config.ReconnectConfig{MinDelay: time.Second, MaxDelay: time.Second, MinSecs: 1, MaxSecs: 1},
		Recording: config.RecordingConfig{Directory: dir, PreEventSeconds: 1, PostEventSeconds: 1, RingMaxMiB: 1, MaxMiB: 2, MaxFiles: 4},
	}}}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := cfg.Validate(); err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := gateway.configure(cfg); err != nil {
		cancel()
		t.Fatal(err)
	}
	input := gateway.inputs["camera"]
	if input.recorder == nil || !gateway.RecordingStatus()["camera"].Enabled {
		cancel()
		t.Fatal("configured recording did not start")
	}
	deadline := time.Now().Add(time.Second)
	for !input.source.Fanout.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !input.source.Fanout.UnitsActive() {
		cancel()
		t.Fatal("recorder did not subscribe to encoded media")
	}
	input.source.Fanout.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}, Random: true, PTS90k: 9000, DTS90k: 9000, Received: time.Now()})
	if err := gateway.TriggerRecording("camera"); err != nil {
		cancel()
		t.Fatal(err)
	}
	input.source.Fanout.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 0x9a}}, PTS90k: 12000, DTS90k: 12000, Received: time.Now()})
	deadline = time.Now().Add(3 * time.Second)
	for input.recorder.Stats().EventFiles == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if input.recorder.Stats().EventFiles != 1 {
		cancel()
		t.Fatal("event trigger did not produce a finalized file")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) == 0 {
		t.Fatal("recording file was not written", err)
	}
	cancel()
	if err := gateway.runManager(cancel); err != nil {
		t.Fatal(err)
	}
	if input.recorder != nil {
		t.Fatal("gateway shutdown did not release its recorder")
	}
}

func TestRemoveAssetIfUnusedSerializesWithLiveConfiguration(t *testing.T) {
	gateway := &Gateway{cfg: &config.Config{
		Branding: config.Branding{LogoFile: "logo.png", LoginLogoFile: "login.png"},
		Filters: []config.Filter{{
			ID: "main", Layers: []config.FilterLayer{{Type: "image", File: "camera.png"}},
			Scenes:         []config.FilterScene{{Layers: []config.FilterLayer{{Type: "clock", Font: "clock.ttf"}}}},
			DirectorScenes: []config.DirectorScene{{Layers: []config.FilterLayer{{Type: "text", Disabled: true, Font: "text.ttf"}}}},
		}},
	}}
	called := false
	remove := func() error { called = true; return nil }
	for _, name := range []string{"logo.png", "camera.png", "LOGIN.PNG", "CLOCK.ttf", "Text.ttf"} {
		unused, err := gateway.RemoveAssetIfUnused(name, remove)
		if err != nil || unused || called {
			t.Fatalf("referenced asset %s was removable, unused=%v err=%v", name, unused, err)
		}
	}
	unused, err := gateway.RemoveAssetIfUnused("unused.png", remove)
	if err != nil || !unused || !called {
		t.Fatalf("unreferenced asset was not removed, unused=%v called=%v err=%v", unused, called, err)
	}
}

func TestGatewayShutdownClosesWHIPWorkerAndUnitSubscription(t *testing.T) {
	if Lite {
		t.Skip("WHIP outputs are standard-edition only")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := &config.Config{LogLevel: "error", FilterMaxWorkers: 2, Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", OnDemand: true, RTSPTransport: "tcp",
		ReadTimeoutSecs: 1, IdleTimeoutSecs: 1, QueueSize: 8,
		Reconnect:   config.ReconnectConfig{MinDelay: time.Second, MaxDelay: time.Second, MinSecs: 1, MaxSecs: 1},
		WHIPOutputs: []config.WHIPOutput{{URL: "http://127.0.0.1:19001/whip"}},
	}}}
	if err := cfg.Validate(); err != nil {
		cancel()
		t.Fatal(err)
	}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(cfg); err != nil {
		cancel()
		t.Fatal(err)
	}
	input := gateway.inputs["camera"]
	if gateway.FilterLimitStatus().Max != 2 {
		cancel()
		t.Fatal("filter concurrency limit was not configured")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !input.source.Fanout.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !input.source.Fanout.UnitsActive() {
		cancel()
		t.Fatal("WHIP publisher did not subscribe to source access units")
	}
	cancel()
	if err := gateway.runManager(cancel); err != nil {
		t.Fatal(err)
	}
	if input.source.Fanout.UnitsActive() {
		t.Fatal("gateway shutdown left a WHIP unit subscription active")
	}
}
