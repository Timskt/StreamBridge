package app

import (
	"context"
	"testing"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

func TestVariantAnimationClockPreservesEncoderRestartAndResetsChangedTemplate(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in := &input{ctx: ctx, cfg: config.Source{QueueSize: 2}}
	v := newVariant(in)
	v.animationClock = filter.NewAnimationClock()
	source := media.NewFanout(2)
	sub, ok := v.output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("failed to reserve rendition output")
	}
	defer sub.Stop()
	defer v.close()

	spec := config.Filter{ID: "animated-rendition"}
	v.restart(spec, source, nil, false)
	if got := v.animationClock.Offset(900000); got != 0 {
		t.Fatalf("initial rendition clock offset = %d, want 0", got)
	}
	v.restart(spec, source, nil, false)
	if got := v.animationClock.Offset(945000); got != 45000 {
		t.Fatalf("encoder restart reset rendition phase, got %d ticks, want 45000", got)
	}
	v.restart(spec, source, nil, true)
	if got := v.animationClock.Offset(990000); got != 0 {
		t.Fatalf("new template did not reset rendition phase, got %d", got)
	}
}

func TestAnimationClockOffsetDoesNotAllocate(t *testing.T) {
	clock := filter.NewAnimationClock()
	clock.Offset(0)
	allocations := testing.AllocsPerRun(1000, func() {
		clock.Offset(90000)
	})
	if allocations != 0 {
		t.Fatalf("animation phase lookup allocates per call: %f allocs/op", allocations)
	}
}

func TestVariantDoesNotRetainAnimationClockForStaticTemplates(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in := &input{ctx: ctx, cfg: config.Source{QueueSize: 2}}
	v := newVariant(in)
	defer v.close()
	if v.animationClock != nil {
		t.Fatal("static variant allocated an animation clock at construction")
	}
	v.restart(config.Filter{ID: "static"}, media.NewFanout(2), nil, true)
	if v.animationClock != nil {
		t.Fatal("static template restart allocated an animation clock")
	}
	static := config.Filter{ID: "static"}
	if static.HasAnimatedLayers() {
		t.Fatal("static filter reported animated layers")
	}
	animated := config.Filter{ID: "animated", DirectorScenes: []config.DirectorScene{{
		ID: "move", Layers: []config.FilterLayer{{Type: "image", Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{{AtMS: 0, X: new(0.0)}}}}},
	}}}
	if !animated.HasAnimatedLayers() {
		t.Fatal("director-only animation was not detected")
	}
}
