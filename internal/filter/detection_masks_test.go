//go:build !lite && !liteweb

package filter

import (
	"image"
	"slices"
	"testing"

	"streambridge/internal/config"
)

func TestDetectionMasksMatchOutputGeometry(t *testing.T) {
	spec := config.Filter{Width: 40, Layers: []config.FilterLayer{
		{Type: "mask", Width: 30, Height: 16, X: 40, Y: 30, Anchor: "center"},
		{Type: "crop", X: 20, Y: 21, Width: 100, Height: 80},
		{Type: "rotate", Angle: 90},
		{Type: "hflip"},
		{Type: "mask", X: 10, Y: 10, Width: 20, Height: 20, Disabled: true},
	}}
	// Center anchor yields [25,22,55,38]. Crop aligns Y down to 20.
	// Rotation followed by horizontal flip exchanges the two axes.
	var scratch [32]image.Rectangle
	got, ok := DetectionMasks(scratch[:0], spec, 200, 120, 40, 50)
	if !ok || !slices.Equal(got, []image.Rectangle{image.Rect(1, 2, 9, 18)}) {
		t.Fatalf("mask projection = %v, supported %v", got, ok)
	}
	if _, ok := DetectionMasks(scratch[:0], spec, 200, 120, 40, 48); ok {
		t.Fatal("different decoded dimensions were accepted")
	}
	spec.Layers[1].Keyframes = &config.LayerKeyframes{}
	if _, ok := DetectionMasks(scratch[:0], spec, 200, 120, 40, 50); ok {
		t.Fatal("animated crop was accepted")
	}
	for _, layer := range []config.FilterLayer{{Type: "image", FullFrame: true}, {Type: "video", FullFrame: true}} {
		spec.Layers = []config.FilterLayer{layer}
		if _, ok := DetectionMasks(scratch[:0], spec, 200, 120, 40, 24); ok {
			t.Fatal("active replacement image accepted")
		}
	}
}

func BenchmarkDetectionMaskProjection(b *testing.B) {
	pct := 50.0
	spec := config.Filter{Width: 1280, Layers: []config.FilterLayer{
		{Type: "mask", Width: 256, Height: 140, X: 90, Y: 90},
		{Type: "blur", Width: 320, Height: 200, XPercent: &pct, YPercent: &pct, Anchor: "center"},
		{Type: "crop", X: 24, Y: 24, Width: 3200, Height: 1600},
		{Type: "hflip"},
	}}
	var scratch [32]image.Rectangle
	b.ReportAllocs()
	for b.Loop() {
		masks, ok := DetectionMasks(scratch[:0], spec, 3840, 2160, 1280, 640)
		if !ok || len(masks) != 2 {
			b.Fatal("mask geometry rejected")
		}
	}
}
