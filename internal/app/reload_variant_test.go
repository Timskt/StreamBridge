//go:build !lite && !liteweb

package app

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/recording"
)

func TestFailedReloadPreservesVirtualRendition(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	fixture := config.Config{
		LogLevel: "error", RTSPListen: busy.Addr().String(),
		Filters: []config.Filter{{ID: "protected", FPS: 10, BitrateKbps: 500,
			Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 24}},
			DirectorScenes: []config.DirectorScene{{ID: "notice", Audio: "camera",
				Layers: []config.FilterLayer{{Type: "box", X: 64, Y: 32, Width: 40, Height: 30}},
			}},
		}},
		Sources: []config.Source{{ID: "cam", URL: "rtsp://127.0.0.1:1/input", RTSPTransport: "tcp", OnDemand: true,
			VirtualChannels: []config.VirtualChannel{{ID: "view", Filter: "protected", Width: 320, Height: 180}},
		}},
	}
	g := runReloadFixture(t, fixture)
	cmd := DirectorCommand{Source: "cam#view", Filter: "virtual-cam-view", Action: "trigger", Scene: "notice", ID: "active", Mode: "insert", TTLSeconds: 60}
	before, err := g.DirectScene(cmd)
	if err != nil || before.Activation != cmd.ID {
		t.Fatalf("activate virtual channel: %v, %+v", err, before)
	}
	viewer, ok := g.Units(cmd.Source)
	if !ok {
		t.Fatal("missing virtual channel")
	}
	defer viewer.Stop()
	in := g.inputs["cam"]
	v := in.virtuals["view"]
	worker, generation := v.done, v.output.Generation()
	root := t.TempDir()
	directory := filepath.Join(root, "cam#view")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(directory, "loop-old.ps.partial")
	if err := os.WriteFile(partial, []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.Filters[0].BitrateKbps = 800
	fixture.Filters[0].Layers[0].Width = 64
	fixture.Filters[0].DirectorScenes = nil
	channel := &fixture.Sources[0].VirtualChannels[0]
	channel.RTSPOutputs = []config.RTSPOutput{{Path: "/view", Username: "test", Password: "fixture-only"}}
	channel.Recording = config.RecordingConfig{Directory: root, PreEventSeconds: 1, PostEventSeconds: 1, RingMaxMiB: 1, MaxMiB: 2, MaxFiles: 4}
	update, err := yaml.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var bind *net.OpError
	if err := g.Reload(update); !errors.As(err, &bind) || bind.Op != "listen" {
		t.Fatalf("expected local port conflict, got %v", err)
	}
	status := DirectorCommand{Source: cmd.Source, Filter: cmd.Filter, Action: "status"}
	after, err := g.DirectScene(status)
	if err != nil || after.Activation != before.Activation || after.NextChange == nil || before.NextChange == nil || !after.NextChange.Equal(*before.NextChange) {
		t.Errorf("failed reload changed activation: %v, %+v", err, after)
	}
	if v.done != worker || v.output.Generation() != generation || v.spec.BitrateKbps != 500 || v.applied.Layers[1].Width != 32 || !v.output.UnitsActive() {
		t.Error("failed reload disturbed the live worker, its mask or subscription")
	}
	if _, err := os.Stat(partial); err != nil || in.virtualRecorders["view"] != nil {
		t.Error("failed reload started recording maintenance")
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	if err := g.Reload(update); err != nil {
		t.Fatal(err)
	}
	after, err = g.DirectScene(status)
	if err != nil || after.Activation != "" || g.inputs["cam"] != in || in.virtuals["view"] != v || v.done == worker || v.output.Generation() == generation || v.applied.Layers[1].Width != 64 || v.spec.BitrateKbps != 800 {
		t.Fatalf("retry failed to publish the replacement graph: %v, %+v", err, after)
	}
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) || in.virtualRecorders["view"] == nil || !viewer.CurrentGeneration(v.output.Generation()) {
		t.Error("retry failed to activate the recorder and retain the subscription")
	}
}

func TestFailedReloadReleasesAllRecordingReservations(t *testing.T) {
	root := t.TempDir()
	fixture := config.Config{LogLevel: "error"}
	for _, id := range []string{"one", "two"} {
		fixture.Sources = append(fixture.Sources, config.Source{ID: id, URL: "rtsp://127.0.0.1:1/" + id,
			RTSPTransport: "tcp", OnDemand: true, MaxSessions: 2,
			RTSPOutputs: []config.RTSPOutput{{Path: "/" + id, Username: "test", Password: "fixture-only", Disabled: true}},
		})
	}
	g := runReloadFixture(t, fixture)
	first := g.inputs["one"].source.Fanout
	if err := os.Mkdir(filepath.Join(root, "one"), 0700); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(root, "one", "loop-interrupted.ps.partial")
	if err := os.WriteFile(partial, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	locked, err := recording.Start(t.Context(), media.NewFanout(2), recording.Config{
		Directory: filepath.Join(root, "two"), SegmentDuration: time.Minute, MaxBytes: 1 << 20, MaxFiles: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Close()
	for i := range fixture.Sources {
		fixture.Sources[i].Recording = config.RecordingConfig{Directory: root, LoopSegmentSeconds: 60, MaxMiB: 2, MaxFiles: 4}
	}
	update, err := yaml.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := g.Reload(update); err == nil || errors.Is(err, ErrRestart) {
			t.Fatalf("expected runtime directory lock conflict, got %v", err)
		}
		if _, err := os.Stat(partial); err != nil || first.Active() || g.inputs["one"].recorder != nil {
			t.Fatal("a later directory lock failure pruned the first directory or started media")
		}
		left, leftOK := first.ReserveUnits(t.Context())
		right, rightOK := first.ReserveUnits(t.Context())
		if leftOK {
			left.Stop()
		}
		if rightOK {
			right.Stop()
		}
		if !leftOK || !rightOK {
			t.Fatal("aborted setup retained a session slot")
		}
	}
	locked.Close()
	if err := g.Reload(update); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) || !first.UnitsActive() || !g.inputs["two"].source.Fanout.UnitsActive() {
		t.Fatal("retry did not activate both recorders and recover the original directory")
	}
}
