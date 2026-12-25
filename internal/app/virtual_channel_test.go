package app

import (
	"context"
	"testing"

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
	in := &input{cfg: config.Source{ID: "camera", VirtualChannels: []config.VirtualChannel{channel}}, ctx: ctx, source: &source.RTSPSource{ID: "camera", Fanout: media.NewFanout(2)}, virtuals: map[string]*variant{}}
	snapshot := in.snapshot()
	if len(snapshot.VirtualChannels) != 1 || snapshot.VirtualChannels[0].ID != "detail" || snapshot.VirtualChannels[0].ChannelID != "channel-detail" || snapshot.VirtualChannels[0].Width != 320 {
		t.Fatalf("virtual channel geometry missing from source status: %+v", snapshot.VirtualChannels)
	}
}

func TestGatewaySubscribeRoutesVirtualChannelWithoutNewSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inInput := &input{cfg: config.Source{ID: "camera"}, ctx: ctx, source: &source.RTSPSource{ID: "camera", Fanout: media.NewFanout(2)}, virtuals: make(map[string]*variant)}
	variant := newVariant(inInput)
	inInput.virtuals["detail"] = variant
	gateway := &Gateway{ctx: ctx, inputs: map[string]*input{"camera": inInput}}
	sub, ok := gateway.subscribe("camera#detail", false)
	if !ok || !variant.output.Active() {
		t.Fatalf("virtual channel subscription was not routed: ok=%v active=%v", ok, variant.output.Active())
	}
	sub.Stop()
	if variant.output.Active() {
		t.Fatal("virtual channel subscription did not release its output")
	}
	variant.close()
}
