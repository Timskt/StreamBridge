package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"
	"gopkg.in/yaml.v3"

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
	t.Cleanup(listener.Close)
	fixture := config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", OnDemand: true, RTSPTransport: "tcp",
		SRTOutputs: []config.SRTOutput{{URL: "srt://" + listener.Addr().String()}},
	}}}
	gateway := runReloadFixture(t, fixture)
	input := gateway.inputs["camera"]
	startReceiver := func(pts int64) <-chan struct{} {
		t.Helper()
		waitPreviewCondition(t, "SRT source subscription", input.source.Fanout.UnitsActive)
		arrived := make(chan error, 1)
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			request, err := listener.Accept2()
			if err != nil {
				arrived <- err
				return
			}
			conn, err := request.Accept()
			if err != nil {
				arrived <- err
				return
			}
			defer conn.Close()
			var packets [188 * 3]byte
			_, err = io.ReadFull(conn, packets[:])
			if err == nil && (packets[0] != 0x47 || packets[188] != 0x47 || packets[376] != 0x47) {
				err = errors.New("invalid MPEG-TS sync bytes")
			}
			arrived <- err
			_, _ = io.Copy(io.Discard, conn)
		}()
		input.source.Fanout.PublishUnit(publisherFixtureKeyframe(pts))
		select {
		case err := <-arrived:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("SRT receiver did not receive MPEG-TS tables and media")
		}
		return closed
	}
	closed := startReceiver(90000)
	fixture.Sources[0].SRTOutputs[0].Disabled = true
	reloadFixture(t, gateway, fixture)
	if gateway.inputs["camera"] != input || input.source.Fanout.UnitsActive() || len(input.srtOutputs) != 0 {
		t.Fatal("pausing SRT retained its publisher or replaced its source")
	}
	select {
	case <-closed:
	case <-time.After(4 * time.Second):
		t.Fatal("paused SRT connection remained open at the receiver")
	}
	fixture.Sources[0].SRTOutputs[0].Disabled = false
	reloadFixture(t, gateway, fixture)
	startReceiver(180000)
}

func publisherFixtureKeyframe(pts int64) media.AccessUnit {
	return media.AccessUnit{
		Codec: media.CodecH264, Random: true, PTS90k: pts, DTS90k: pts,
		NALUs: [][]byte{{0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01, 0x40, 0x16, 0xec, 0x04, 0x40}, {0x68, 0xce, 0x06, 0xe2}, {0x65, 0x88, 0x84, 0x00}},
	}
}

func TestGatewayStartsAndStopsConfiguredRecorder(t *testing.T) {
	if Lite {
		t.Skip("recording is standard-edition only")
	}
	dir := filepath.Join(t.TempDir(), "recordings")
	fixture := config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", OnDemand: true, RTSPTransport: "tcp",
		Recording: config.RecordingConfig{Directory: dir, PreEventSeconds: 1, PostEventSeconds: 1, RingMaxMiB: 1, MaxMiB: 2, MaxFiles: 4},
	}}}
	gateway := runReloadFixture(t, fixture)
	input := gateway.inputs["camera"]
	if input.recorder == nil || !gateway.RecordingStatus()["camera"].Enabled {
		t.Fatal("configured recording did not start")
	}
	fanout := input.source.Fanout
	record := func(pts int64) {
		t.Helper()
		waitPreviewCondition(t, "recorder subscription", fanout.UnitsActive)
		fanout.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}, Random: true, PTS90k: pts, DTS90k: pts, Received: time.Now()})
		if err := gateway.TriggerRecording("camera"); err != nil {
			t.Fatal(err)
		}
		fanout.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 0x9a}}, PTS90k: pts + 3000, DTS90k: pts + 3000, Received: time.Now()})
		// Finalization includes both file and directory fsync. Allow slower
		// storage to complete without changing the one-second capture window.
		deadline := time.Now().Add(15 * time.Second)
		for {
			stats := input.recorder.Stats()
			if stats.FailedEvents != 0 || time.Now().After(deadline) {
				t.Fatalf("recording at PTS %d did not finish: %+v", pts, stats)
			}
			if stats.EventFiles == 1 {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	record(9000)
	files := filepath.Join(dir, "camera", "event-*.ps")
	entries, err := filepath.Glob(files)
	if err != nil || len(entries) != 1 {
		t.Fatal("first recording file was not written", err)
	}
	firstPath := entries[0]
	fixture.Sources[0].Recording.Disabled = true
	reloadFixture(t, gateway, fixture)
	if gateway.inputs["camera"] != input || input.recorder != nil || fanout.UnitsActive() || gateway.RecordingStatus()["camera"].Enabled {
		t.Fatal("paused recording kept its subscription or replaced the source")
	}
	if err := gateway.TriggerRecording("camera"); err == nil {
		t.Fatal("paused recording accepted an event")
	}
	fixture.Sources[0].Recording.Disabled = false
	reloadFixture(t, gateway, fixture)
	if input.recorder == nil || input.recordingConfig != fixture.Sources[0].Recording {
		t.Fatal("resuming recording lost its original settings")
	}
	record(18000)
	entries, err = filepath.Glob(files)
	if err != nil || len(entries) != 2 {
		t.Fatal("resumed recording did not add a file alongside the paused one", err)
	}
	if _, err := os.Stat(firstPath); err != nil {
		t.Fatal("paused recording did not preserve its original file", err)
	}
}

func runReloadFixture(t *testing.T, fixture config.Config) *Gateway {
	t.Helper()
	raw, err := yaml.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	g := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := g.configure(cfg); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.runManager(cancel) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
			for _, in := range g.inputs {
				if in.recorder != nil || in.source.Fanout.Active() {
					t.Errorf("gateway shutdown did not release the recorder and media subscriptions for %s", in.cfg.ID)
				}
			}
		case <-time.After(3 * time.Second):
			t.Error("gateway shutdown timed out")
		}
	})
	select {
	case <-g.manager.Started():
	case <-time.After(3 * time.Second):
		t.Fatal("gateway startup timed out")
	}
	return g
}

func reloadFixture(t *testing.T, gateway *Gateway, fixture config.Config) {
	t.Helper()
	raw, err := yaml.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.Reload(raw); err != nil {
		t.Fatal(err)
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
	started, stopped := make(chan struct{}, 2), make(chan struct{}, 2)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		started <- struct{}{}
		select {
		case <-r.Context().Done():
			stopped <- struct{}{}
		case <-time.After(5 * time.Second):
			w.WriteHeader(http.StatusRequestTimeout)
		}
	}))
	t.Cleanup(peer.Close)
	fixture := config.Config{LogLevel: "error", FilterMaxWorkers: 2, Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", OnDemand: true, RTSPTransport: "tcp",
		WHIPOutputs: []config.WHIPOutput{{URL: peer.URL + "/whip"}},
	}}}
	gateway := runReloadFixture(t, fixture)
	input := gateway.inputs["camera"]
	if gateway.FilterLimitStatus().Max != 2 {
		t.Fatal("filter concurrency limit was not configured")
	}
	beginOffer := func(pts int64) {
		t.Helper()
		waitPreviewCondition(t, "WHIP source subscription", input.source.Fanout.UnitsActive)
		input.source.Fanout.PublishUnit(publisherFixtureKeyframe(pts))
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("receiver did not see a WHIP offer")
		}
	}
	beginOffer(90000)
	fixture.Sources[0].WHIPOutputs[0].Disabled = true
	reloadFixture(t, gateway, fixture)
	if gateway.inputs["camera"] != input || input.source.Fanout.UnitsActive() || len(input.whipOutputs) != 0 {
		t.Fatal("pausing WHIP retained a publisher or replaced its source")
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("pausing WHIP did not cancel a pending offer")
	}
	fixture.Sources[0].WHIPOutputs[0].Disabled = false
	reloadFixture(t, gateway, fixture)
	beginOffer(180000)
}
