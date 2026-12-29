package app

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/source"
)

func TestVirtualChannelSpecAddsBoundedCropAndScaling(t *testing.T) {
	channel := config.VirtualChannel{ID: "detail", X: 10, Y: 20, Width: 320, Height: 180, OutputWidth: 160, OutputHeight: 90}
	spec, err := virtualChannelSpec("camera", channel, config.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if spec.ID != "virtual-camera-detail" || spec.Width != 160 || spec.Height != 90 || len(spec.Layers) != 1 {
		t.Fatalf("unexpected virtual filter: %+v", spec)
	}
	if layer := spec.Layers[0]; layer.Type != "crop" || layer.X != 10 || layer.Y != 20 || layer.Width != 320 || layer.Height != 180 {
		t.Fatalf("virtual crop not preserved: %+v", spec.Layers[0])
	}
}

func TestVirtualChannelSpecPreservesBaseFilterLayers(t *testing.T) {
	channel := config.VirtualChannel{ID: "detail", X: 0, Y: 0, Width: 320, Height: 180, Filter: "detail"}
	base := config.Filter{ID: "detail", Layers: []config.FilterLayer{{Type: "sharpen"}}}
	spec, err := virtualChannelSpec("camera", channel, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Layers) != 2 || spec.Layers[0].Type != "crop" || spec.Layers[1].Type != "sharpen" {
		t.Fatalf("base filter layer was not preserved: %+v", spec.Layers)
	}
}

func TestInputSnapshotReportsVirtualChannelGeometry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	channel := config.VirtualChannel{ID: "detail", Name: "Detail", ChannelID: "channel-detail", X: 2, Y: 4, Width: 320, Height: 180}
	in := &input{cfg: config.Source{ID: "camera"}, virtualChannels: []config.VirtualChannel{channel}, ctx: ctx, source: &source.RTSPSource{ID: "camera", Fanout: media.NewFanout(2)}, virtuals: map[string]*variant{}}
	snapshot := in.snapshot()
	if len(snapshot.VirtualChannels) != 1 || snapshot.VirtualChannels[0].ID != "detail" || snapshot.VirtualChannels[0].ChannelID != "channel-detail" || snapshot.VirtualChannels[0].Width != 320 {
		t.Fatalf("virtual channel geometry missing from source status: %+v", snapshot.VirtualChannels)
	}
}

func TestVirtualChannelRecordingCanBeEnabledAndDisabledWithoutRestart(t *testing.T) {
	if Lite {
		t.Skip("virtual-channel recording is Standard-only")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	channel := config.VirtualChannel{ID: "detail", ChannelID: "channel-detail", X: 0, Y: 0, Width: 320, Height: 180}
	cfg := &config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "camera", URL: "rtsp://127.0.0.1:1/live", RTSPTransport: "tcp", OnDemand: true,
		ReadTimeoutSecs: 1, IdleTimeoutSecs: 1, QueueSize: 16,
		Reconnect:       config.ReconnectConfig{MinDelay: time.Second, MaxDelay: time.Second, MinSecs: 1, MaxSecs: 1},
		VirtualChannels: []config.VirtualChannel{channel},
	}}}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(cfg); err != nil {
		cancel()
		t.Fatal(err)
	}
	managerDone := make(chan error, 1)
	go func() { managerDone <- gateway.manager.Run(ctx) }()
	select {
	case <-gateway.manager.Started():
	case <-time.After(time.Second):
		cancel()
		<-managerDone
		t.Fatal("local GB manager did not start")
	}
	input := gateway.inputs["camera"]
	next := *cfg
	next.Sources = append([]config.Source(nil), cfg.Sources...)
	next.Sources[0].VirtualChannels = append([]config.VirtualChannel(nil), cfg.Sources[0].VirtualChannels...)
	next.Sources[0].VirtualChannels[0].Recording = config.RecordingConfig{
		Directory: filepath.Join(t.TempDir(), "events"), PreEventSeconds: 1, PostEventSeconds: 1, RingMaxMiB: 1, MaxMiB: 2, MaxFiles: 4,
	}
	if RequiresRestart(cfg, &next) {
		t.Fatal("enabling a new virtual recording was reported as requiring restart")
	}
	if err := gateway.configure(&next); err != nil {
		cancel()
		t.Fatal(err)
	}
	if input.virtualRecorders["detail"] == nil || !input.snapshot().VirtualChannels[0].Recording {
		cancel()
		t.Fatal("virtual recording did not start or status did not update")
	}
	disabled := next
	disabled.Sources = append([]config.Source(nil), next.Sources...)
	disabled.Sources[0].VirtualChannels = append([]config.VirtualChannel(nil), next.Sources[0].VirtualChannels...)
	disabled.Sources[0].VirtualChannels[0].Recording.Disabled = true
	if RequiresRestart(&next, &disabled) {
		t.Fatal("disabling a virtual recording was reported as requiring restart")
	}
	if err := gateway.configure(&disabled); err != nil {
		cancel()
		t.Fatal(err)
	}
	if input.virtualRecorders["detail"] != nil || input.snapshot().VirtualChannels[0].Recording {
		cancel()
		t.Fatal("virtual recording was not stopped or status did not update")
	}
	if err := gateway.configure(&next); err != nil {
		t.Fatal(err)
	}
	viewer, ok := gateway.Units("camera#detail")
	if !ok || input.virtualRecorders["detail"] == nil {
		t.Fatal("resuming virtual recording did not preserve the channel and recording settings")
	}
	defer viewer.Stop()
	disabled.Sources[0].VirtualChannels[0] = next.Sources[0].VirtualChannels[0]
	disabled.Sources[0].VirtualChannels[0].Disabled = true
	if RequiresRestart(&next, &disabled) {
		t.Fatal("pausing a virtual channel with recording required a restart")
	}
	if err := gateway.configure(&disabled); err != nil {
		t.Fatal(err)
	}
	status := input.snapshot().VirtualChannels[0]
	if !status.Disabled || status.Recording || input.virtualRecorders["detail"] != nil || gateway.inputs["camera"] != input {
		t.Fatal("paused channel retained its recorder or replaced its source")
	}
	if _, ok := gateway.Units("camera#detail"); ok || gateway.TriggerRecording("camera#detail") == nil {
		t.Fatal("paused channel accepted new viewers or event recordings")
	}
	select {
	case _, open := <-viewer.C:
		if open {
			t.Fatal("paused channel is still sending media")
		}
	case <-time.After(time.Second):
		t.Fatal("paused channel did not release viewers")
	}
	if err := gateway.configure(&next); err != nil {
		t.Fatal(err)
	}
	if !input.snapshot().VirtualChannels[0].Recording || input.virtualRecorders["detail"] == nil {
		t.Fatal("resumed channel failed to restart recording")
	}
	cancel()
	if err := <-managerDone; err != nil {
		t.Fatal(err)
	}
	for _, input := range gateway.inputs {
		input.closeRecorder()
		input.wait()
	}
}

func TestGatewaySubscribeRoutesVirtualChannelWithoutNewSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inInput := &input{cfg: config.Source{ID: "camera"}, ctx: ctx, source: &source.RTSPSource{ID: "camera", Fanout: media.NewFanout(2)}, virtuals: make(map[string]*variant)}
	variant := newVariant(inInput)
	inInput.virtuals["detail"] = variant
	gateway := &Gateway{ctx: ctx, inputs: map[string]*input{"camera": inInput}}
	sub, ok := gateway.Preview("camera#detail")
	if !ok || !variant.output.Active() {
		t.Fatalf("virtual channel subscription was not routed: ok=%v active=%v", ok, variant.output.Active())
	}
	sub.Stop()
	if variant.output.Active() {
		t.Fatal("virtual channel subscription did not release its output")
	}
	variant.close()
}
