//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func checkpointAppearance(t *testing.T, path string, seconds int, repeat string, output ...config.AppearanceOutput) liveAppearanceFixture {
	t.Helper()
	live := config.AppearanceLiveDuration{AfterSeconds: seconds, Repeat: repeat, Restart: "resume"}
	if len(output) > 0 {
		live.Output = &output[0]
	}
	if repeat != "once" {
		live.IntervalSeconds, live.MaxRuns = 2, 2
	}
	spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, {Type: "clock", Appearance: &config.AppearanceRule{
		ID: "notice", Mode: "live_duration", DurationSeconds: 2, LiveDuration: &live,
	}}}}
	g, in := detectionGateway(t)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.appearanceCheckpoints.init(&config.Config{Filters: []config.Filter{spec}}, path)
	v := newVariant(in)
	in.variants[spec.ID] = v
	if err := v.apply(g, in, spec); err != nil {
		t.Fatal(err)
	}
	g.appearanceCheckpoints.finishRestore()
	return liveAppearanceFixture{t, g, in, v, spec}
}

func (f liveAppearanceFixture) saveCheckpoint() {
	f.app.mu.Lock()
	f.app.captureAppearanceCheckpoints(time.Now(), true)
	f.app.mu.Unlock()
	f.app.appearanceCheckpoints.close()
}

func TestAppearanceCheckpointContinuesPausedAndSkipped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	target := media.DeliveryTarget{Protocol: "gb28181", ID: "primary"}
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "interval")
		sub := fixture.variant.output.Subscribe(t.Context())
		defer sub.Stop()
		command := AppearanceCommand{Source: "cam", Filter: "main", Rule: "notice", Action: "skip_next"}
		if _, err := fixture.app.Appearance(command); err != nil {
			t.Fatal(err)
		}
		fixture.write(target, sub)
		for range 3 {
			time.Sleep(time.Second)
			fixture.write(target, sub)
		}
		fixture.status("waiting", 1, 0)
		command.Action = "pause"
		if _, err := fixture.app.Appearance(command); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		fixture.status("paused", 1, 0)
		fixture.saveCheckpoint()
	})

	raw, err := os.ReadFile(config.AppearanceCheckpointPaths(path)[0])
	if err != nil || bytes.Contains(raw, []byte("notice")) || bytes.Contains(raw, []byte("primary")) || !bytes.Contains(raw, []byte(`"skipped":1`)) {
		t.Fatalf("unexpected private checkpoint: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "interval")
		if state := fixture.status("waiting", 1, 0); state.Checkpoint != "ready" || state.PauseReason != "awaiting_live_frame" {
			t.Fatalf("unexpected restored state: %+v", state)
		}
		preview := fixture.variant.output.Subscribe(t.Context())
		defer preview.Stop()
		time.Sleep(time.Hour)
		fixture.status("waiting", 1, 0)
		fixture.write(target, preview)
		fixture.status("waiting", 1, 0)
		time.Sleep(time.Second)
		fixture.write(target, preview)
		fixture.status("active", 0, 1)
		time.Sleep(2 * time.Second)
		fixture.status("finished", 0, 1)
		fixture.saveCheckpoint()
	})
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "interval")
		defer fixture.app.appearanceCheckpoints.close()
		fixture.status("finished", 0, 1)
	})
}

func TestAppearanceCheckpointDueRequiresNewLiveFrame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "once")
		// A checkpoint can be captured after the network crossed its
		// threshold and before the branch watcher acquires Gateway.mu.
		state := fixture.variant.appearances["notice"]
		fixture.app.mu.Lock()
		state.live.anchor = -2 * time.Second
		fixture.app.mu.Unlock()
		fixture.saveCheckpoint()
	})
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "once")
		defer fixture.app.appearanceCheckpoints.close()
		sub := fixture.variant.output.Subscribe(t.Context())
		defer sub.Stop()
		fixture.status("waiting", 2, 0)
		time.Sleep(time.Hour)
		fixture.status("waiting", 2, 0)
		fixture.write(media.DeliveryTarget{Protocol: "rtsp", ID: "/live"}, sub)
		fixture.status("active", 0, 1)
	})
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 3, "once")
		defer fixture.app.appearanceCheckpoints.close()
		fixture.status("waiting", 0, 0)
	})
}

func TestAppearanceCheckpointRestoresOnlyTheSameOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	first := config.AppearanceOutput{Protocol: "rtsp", ID: "/first"}
	second := config.AppearanceOutput{Protocol: "rtsp", ID: "/second"}
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "once", first)
		sub := fixture.variant.output.Subscribe(t.Context())
		defer sub.Stop()
		fixture.write(media.DeliveryTarget(first), sub)
		time.Sleep(time.Second)
		fixture.write(media.DeliveryTarget(first), sub)
		fixture.status("waiting", 1, 0)
		fixture.saveCheckpoint()
	})
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "once", first)
		defer fixture.app.appearanceCheckpoints.close()
		if state := fixture.status("waiting", 1, 0); state.PauseReason != "awaiting_live_frame" {
			t.Fatalf("restored clock advanced without an output: %+v", state)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "once", second)
		defer fixture.app.appearanceCheckpoints.close()
		sub := fixture.variant.output.Subscribe(t.Context())
		defer sub.Stop()
		fixture.write(media.DeliveryTarget(first), sub)
		time.Sleep(time.Second)
		fixture.write(media.DeliveryTarget(first), sub)
		fixture.status("waiting", 0, 0)
		fixture.write(media.DeliveryTarget(second), sub)
		time.Sleep(time.Second)
		fixture.write(media.DeliveryTarget(second), sub)
		fixture.status("waiting", 1, 0)
	})
}

func TestAppearanceCheckpointRejectsDamagedOrLockedState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	state := config.AppearanceCheckpointPaths(path)[0]
	broken := []byte(`{"version":1,"entries":{"bad":{}}}`)
	if err := os.WriteFile(state, broken, 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 2, "once")
		if status := fixture.status("waiting", 0, 0); status.Checkpoint != "unavailable" {
			t.Fatalf("invalid storage status: %+v", status)
		}
		fixture.saveCheckpoint()
	})
	if raw, err := os.ReadFile(state); err != nil || !bytes.Equal(raw, broken) {
		t.Fatalf("damaged checkpoint was replaced: %v", err)
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	first, _, _ := openAppearanceCheckpointDisk(path)
	if first == nil {
		t.Fatal("cannot open checkpointer")
	}
	defer first.close()
	if second, _, _ := openAppearanceCheckpointDisk(path); second != nil {
		second.close()
		t.Fatal("second instance opened the same checkpoint")
	}
}

func TestAppearanceCheckpointFailedReloadKeepsClock(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	const id = "notice"
	live := config.AppearanceLiveDuration{AfterSeconds: 10, Restart: "resume"}
	f := config.Filter{ID: "main", Width: 160, Height: 96, FPS: 10,
		Layers: []config.FilterLayer{{Type: "box", X: 64, Y: 32, Width: 32, Height: 16, Appearance: &config.AppearanceRule{
			ID: id, Mode: "live_duration", DurationSeconds: 2, LiveDuration: &live,
		}}}}
	candidate := config.Config{LogLevel: "error", RTSPListen: busy.Addr().String(), Filters: []config.Filter{f}, Sources: []config.Source{{
		ID: "cam", URL: "rtsp://127.0.0.1:1/camera", OnDemand: true,
		SRTOutputs: []config.SRTOutput{{URL: "srt://127.0.0.1:1", Filter: f.ID}},
	}}}
	encode := func(c config.Config) []byte {
		t.Helper()
		raw, err := yaml.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	cfg, err := config.Parse(encode(candidate))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	g := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	g.appearanceCheckpoints.init(cfg, path)
	if err := g.configure(cfg); err != nil {
		cancel()
		g.appearanceCheckpoints.close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.runManager(cancel) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		g.appearanceCheckpoints.close()
	}()
	select {
	case <-g.manager.Started():
	case <-time.After(3 * time.Second):
		t.Fatal("local gateway startup timeout")
	}
	old := g.inputs["cam"].variants[f.ID].appearances[id]
	g.mu.Lock()
	old.live.anchor = -5 * time.Second
	g.mu.Unlock()
	// Include both a replacement source and an updated rule. Staging the
	// replacement must not consume the old progress when RTSP cannot bind.
	candidate.Sources[0].URL = "rtsp://127.0.0.1:1/replacement"
	candidate.Sources[0].RTSPOutputs = []config.RTSPOutput{{Path: "/live", Username: "fixture", Password: "fixture-only", Filter: f.ID}}
	candidate.Filters[0].Layers[0].Appearance = &config.AppearanceRule{
		ID: id, Mode: "live_duration", DurationSeconds: 2, LiveDuration: &config.AppearanceLiveDuration{AfterSeconds: 20, Restart: "resume"},
	}
	var bindErr *net.OpError
	if err := g.Reload(encode(candidate)); !errors.As(err, &bindErr) || bindErr.Op != "listen" {
		t.Fatalf("expected RTSP bind to fail: %v", err)
	}
	status, err := g.AppearanceStatus("cam", f.ID)
	if err != nil || len(status.Appearances) != 1 || status.Appearances[0].LiveDuration.ElapsedSeconds != 5 || status.Appearances[0].LiveDuration.ThresholdSeconds != 10 {
		t.Fatalf("failed reload disturbed cumulative clock: %+v, %v", status.Appearances, err)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	// Retain the old rule in a new worker and verify its clock is transferred.
	candidate.Filters[0].Layers[0].Appearance = &old.plan.Rule
	if err := g.Reload(encode(candidate)); err != nil {
		t.Fatalf("reload after releasing the port: %v", err)
	}
	status, err = g.AppearanceStatus("cam", f.ID)
	if err != nil || len(status.Appearances) != 1 || status.Appearances[0].LiveDuration.ElapsedSeconds != 5 || status.Appearances[0].LiveDuration.PauseReason != "awaiting_live_frame" {
		t.Fatalf("same definition did not continue after reload: %+v, %v", status.Appearances, err)
	}
}
