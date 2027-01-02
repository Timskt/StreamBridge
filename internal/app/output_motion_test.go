//go:build !lite && !liteweb

package app

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/source"
)

func TestOutputMotionKeepsLayerAnimationPhase(t *testing.T) {
	in := &input{ctx: t.Context(), source: &source.RTSPSource{Fanout: media.NewFanout(2)}}
	v := newVariant(in)
	v.animationClock = filter.NewAnimationClock()
	var g Gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	defer v.close()
	engine, err := automation.NewDirector(automation.DirectorLimits{MaxActions: 32, MaxOverlays: 8})
	if err != nil {
		t.Fatal(err)
	}
	v.spec = config.Filter{ID: "animated"}
	v.director = &directorState{engine: engine}
	now := time.Now()
	v.refreshDirector(&g, in, now)
	v.animationClock.Offset(900000)
	v.director.motion = &outputMotionState{id: "play", expires: now.Add(time.Minute),
		playback: config.MotionPlayback{Epoch: 1, MotionTrack: config.MotionTrack{Version: 1, Frames: []config.MotionFrame{
			{AtMS: 0, X: .5, Y: .5, Zoom: 1}, {AtMS: 3000, X: .3, Y: .3, Zoom: 2},
		}}}}
	v.refreshDirector(&g, in, now)
	if offset := v.animationClock.Offset(945000); offset != 45000 || v.applied.Motion == nil {
		t.Fatalf("starting motion lost layer phase, offset = %d", offset)
	}
	v.stopOutputMotion(now.Add(time.Second), "cancelled")
	v.refreshDirector(&g, in, now.Add(time.Second))
	if offset := v.animationClock.Offset(990000); offset != 90000 || v.applied.Motion != nil {
		t.Fatalf("stopping motion lost layer phase, offset = %d", offset)
	}
	v.spec.Layers = []config.FilterLayer{{Type: "mask", FullFrame: true}}
	v.refreshDirector(&g, in, now.Add(time.Second))
	if offset := v.animationClock.Offset(1035000); offset != 0 {
		t.Fatalf("a changed scene should reset layer phase, offset = %d", offset)
	}
}

func TestRTSPBindFailureKeepsActiveOutputMotion(t *testing.T) {
	for _, tt := range []struct {
		name         string
		hasPublisher bool
	}{
		{name: "first_rtsp_output"},
		{name: "existing_publish_only", hasPublisher: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			busy, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer busy.Close()
			addr := busy.Addr().String()
			cfg := config.Config{LogLevel: "error", RTSPListen: addr, Filters: []config.Filter{{
				ID: "motion", Width: 320, Height: 180, FPS: 10, GOP: 10, BitrateKbps: 500,
				OutputMotions: []config.OutputMotion{{ID: "path", Track: config.MotionTrack{Version: 1, Frames: []config.MotionFrame{
					{AtMS: 0, X: .5, Y: .5, Zoom: 1}, {AtMS: 60000, X: .3, Y: .5, Zoom: 2},
				}}}},
			}}, Sources: []config.Source{{
				ID: "camera", URL: "rtsp://127.0.0.1:1/live", RTSPTransport: "tcp", OnDemand: true,
				SRTOutputs: []config.SRTOutput{{URL: "srt://127.0.0.1:1", Filter: "motion"}},
			}}}
			if tt.hasPublisher {
				cfg.Sources[0].RTSPOutputs = []config.RTSPOutput{{PublishURL: "rtsp://127.0.0.1:1/publish"}}
			}
			encode := func(cfg config.Config) []byte {
				t.Helper()
				data, err := yaml.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			initial, err := config.Parse(encode(cfg))
			if err != nil {
				t.Fatal(err)
			}
			if err := initial.Validate(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			ready := make(chan *Gateway, 1)
			go func() {
				done <- RunWithOptions(ctx, initial, "motion-reload-test", Options{Serve: func(ctx context.Context, g *Gateway) error {
					ready <- g
					<-ctx.Done()
					return nil
				}})
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(5 * time.Second):
					t.Error("local gateway did not stop")
				}
			})
			var g *Gateway
			select {
			case g = <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("local gateway did not start")
			}
			command := DirectorCommand{Source: "camera", Filter: "motion", Action: "motion_start", Scene: "path", ID: "active", Output: "srt:0"}
			before, err := g.DirectEditorScene(command, initial)
			if err != nil || before.Motion == nil {
				t.Fatalf("start motion: %v, status %+v", err, before)
			}
			currentSource := func() *source.RTSPSource {
				g.mu.Lock()
				defer g.mu.Unlock()
				return g.inputs[command.Source].source
			}
			initialSource := currentSource()
			cfg.Filters[0].BitrateKbps = 700
			cfg.Sources[0].RTSPOutputs = append(cfg.Sources[0].RTSPOutputs, config.RTSPOutput{Path: "live", Username: "reader", Password: "local-test-pass"})
			update := encode(cfg)
			var bindErr *net.OpError
			if err := g.Reload(update); !errors.As(err, &bindErr) || bindErr.Op != "listen" {
				t.Fatalf("expected RTSP bind failure, got %v", err)
			}
			statusCmd := DirectorCommand{Source: command.Source, Filter: command.Filter, Action: "status"}
			after, err := g.DirectScene(statusCmd)
			if err != nil || after.Motion == nil || after.Motion.ID != before.Motion.ID || !after.Motion.ExpiresAt.Equal(before.Motion.ExpiresAt) {
				t.Fatalf("failed reload changed motion: before %+v, after %+v, error %v", before.Motion, after.Motion, err)
			}
			applied, ok := g.ConfigSnapshot()
			if !ok || applied.Filters[0].BitrateKbps != 500 || !slices.Equal(applied.Sources[0].RTSPOutputs, initial.Sources[0].RTSPOutputs) {
				t.Fatal("failed reload published part of the new configuration")
			}
			if err := busy.Close(); err != nil {
				t.Fatal(err)
			}
			if err := g.Reload(update); err != nil {
				t.Fatalf("reload after releasing the port: %v", err)
			}
			applied, ok = g.ConfigSnapshot()
			if !ok || applied.Filters[0].BitrateKbps != 700 || !slices.Equal(applied.Sources[0].RTSPOutputs, cfg.Sources[0].RTSPOutputs) {
				t.Fatal("successful reload did not publish the next configuration")
			}
			if currentSource() != initialSource {
				t.Fatal("adding an RTSP output replaced its source")
			}
			after, err = g.DirectScene(statusCmd)
			if err != nil || after.Motion != nil || !slices.ContainsFunc(after.Events, func(event DirectorEvent) bool {
				return event.ID == command.ID && event.Action == "motion_stop" && event.Result == "config_changed"
			}) {
				t.Fatalf("successful reload failed to retire the previous motion: %+v, error %v", after, err)
			}
			conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
			if err != nil {
				t.Fatalf("RTSP listener unavailable after successful reload: %v", err)
			}
			conn.Close()
		})
	}
}
