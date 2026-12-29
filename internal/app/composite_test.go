package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// The fake cameras reference missing paths on our own loopback listener. No
// IDR arrives, so the worker only needs an inventory of supported encoders.
func TestCompositeLifecycle(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	t.Setenv("TEST_GRID_PASSWORD", "local-test")
	raw := fmt.Sprintf(`rtsp_listen: "%[1]s"
log_level: error
filter_max_workers: 1
sources:
  - id: grid
    composite: {sources: [west, east]}
    rtsp_outputs: [{path: /grid, username: local, password: "${TEST_GRID_PASSWORD}"}]
  - {id: east, url: "rtsp://%[1]s/east", max_sessions: 1}
  - {id: west, url: "rtsp://%[1]s/west", max_sessions: 1}
`, addr)
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if Lite {
		err := g.configure(cfg)
		if err == nil || !strings.Contains(err.Error(), "composite") || !strings.Contains(err.Error(), "standard") {
			t.Fatalf("%s should explicitly reject composite inputs: %v", Edition, err)
		}
		if g.manager != nil || g.rtsp != nil || len(g.inputs) != 0 {
			t.Fatal("feature rejection left running sources or listeners")
		}
		return
	}
	if runtime.GOOS == "windows" {
		probe, err := exec.LookPath("ffmpeg")
		if err != nil {
			t.Skip("FFmpeg unavailable on Windows")
		}
		t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	} else {
		probe := filepath.Join(t.TempDir(), "ffmpeg")
		if err := os.WriteFile(probe, []byte("#!/bin/sh\necho ' V..... libx264'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	}
	if err := g.configure(cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.runManager(cancel) }()
	select {
	case <-g.manager.Started():
	case <-time.After(3 * time.Second):
		t.Fatal("local manager did not start")
	}
	grid, west, east := g.inputs["grid"], g.inputs["west"], g.inputs["east"]
	output := grid.source.Fanout
	checkState := func(active bool) {
		t.Helper()
		state, slots := "idle", 0
		if active {
			state, slots = "waiting_keyframe", 1
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			limit := g.FilterLimitStatus()
			if grid.snapshot().State == state && limit.Active == slots && limit.Waiting == 0 &&
				west.source.Fanout.UnitsActive() == active && east.source.Fanout.UnitsActive() == active {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("want %s, got %s, slots=%+v, west=%v east=%v", state, grid.snapshot().State, limit, west.source.Fanout.Active(), east.source.Fanout.Active())
			}
			time.Sleep(time.Millisecond)
		}
	}
	checkState(false)
	viewer, ok := g.Units("grid")
	if !ok {
		t.Fatal("grid subscription failed")
	}
	defer viewer.Stop()
	ps, ok := g.Preview("grid")
	if !ok {
		t.Fatal("grid PS subscription failed")
	}
	defer ps.Stop()
	checkState(true)
	previous := grid.done
	if err := g.Reload([]byte(raw + "filters: [{id: masked}]\n")); err != nil {
		t.Fatal(err)
	}
	// A filtered preview would wait on the grid while competing with it
	// for the only worker slot. Reject it before creating any dependency.
	if _, ok := g.Units("grid/masked"); ok || len(grid.variants) != 0 {
		t.Fatal("preview bypassed the composite worker dependency check")
	}
	if err := g.Reload([]byte(strings.Replace(raw, "west, east", "west, missing", 1))); err == nil {
		t.Fatal("invalid feed accepted")
	}
	if grid.done != previous {
		t.Fatal("unrelated or rejected reload restarted the grid")
	}
	// The old producer's queued frame must not reach viewers after the swap.
	output.PublishUnit(media.AccessUnit{Codec: media.CodecH264, PTS90k: 100})
	if err := g.Reload([]byte(strings.Replace(raw, "/west", "/replacement", 1))); err != nil {
		t.Fatal(err)
	}
	old := west
	west = g.inputs["west"]
	if g.inputs["grid"] != grid || grid.source.Fanout != output || g.inputs["east"] != east || west == old || old.source.Fanout.Active() {
		t.Fatal("camera swap replaced an unrelated input or retained the retired camera")
	}
	if grid.feeds["west"] != west.source.Fanout || grid.feeds["east"] != east.source.Fanout || previous == grid.done {
		t.Fatal("composite worker did not rebind to the new feeds")
	}
	select {
	case <-previous:
	default:
		t.Fatal("retired composite worker still running")
	}
	checkState(true)
	output.PublishUnit(media.AccessUnit{Codec: media.CodecH264, PTS90k: 200})
	select {
	case frame, open := <-viewer.C:
		frame.Release()
		if !open || frame.Timestamp90k != 200 {
			t.Fatal("existing viewer closed or received a stale frame")
		}
	case <-time.After(time.Second):
		t.Fatal("existing viewer did not receive the new output")
	}
	viewer.Stop()
	checkState(true)
	ps.Stop()
	checkState(false)
	viewer, ok = g.Units("grid")
	if !ok {
		t.Fatal("resubscribe failed")
	}
	defer viewer.Stop()
	checkState(true)
	paused := strings.Replace(raw, "id: west, url", "id: west, disabled: true, url", 1)
	if err := g.Reload([]byte(paused)); err != nil {
		t.Fatal(err)
	}
	if g.inputs["east"] != east || west.source.Fanout.Active() || east.source.Fanout.Active() || output.Active() || g.FilterLimitStatus().Active != 0 {
		t.Fatal("pausing one camera retained its composite subscriptions or replaced the other camera")
	}
	for _, id := range []string{"grid", "west"} {
		if g.inputs[id].snapshot().State != "disabled" {
			t.Fatalf("%s did not report the effective paused state", id)
		}
		if _, ok := g.Units(id); ok {
			t.Fatalf("%s accepted a new viewer while paused", id)
		}
	}
	select {
	case frame, open := <-viewer.C:
		frame.Release()
		if open {
			t.Fatal("paused composite viewer received a frame")
		}
	case <-time.After(time.Second):
		t.Fatal("paused composite did not close its viewer")
	}
	if g.cfg.Sources[0].Disabled || strings.Join(g.cfg.Sources[0].Composite.Sources, ",") != "west,east" {
		t.Fatal("the effective pause changed the saved composite layout")
	}
	if err := g.Reload([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	grid, west = g.inputs["grid"], g.inputs["west"]
	if g.inputs["east"] != east {
		t.Fatal("resuming the paused camera replaced the other camera")
	}
	viewer, ok = g.Units("grid")
	if !ok {
		t.Fatal("resumed composite did not admit a viewer")
	}
	defer viewer.Stop()
	checkState(true)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gateway shutdown blocked with an active composite viewer")
	}
	checkState(false)
	select {
	case _, open := <-viewer.C:
		if open {
			t.Fatal("composite viewer still open after shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("composite viewer was not cancelled")
	}
}
