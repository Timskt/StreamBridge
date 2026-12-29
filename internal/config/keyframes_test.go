package config

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLayerKeyframesRoundTrip(t *testing.T) {
	left := FilterLayer{Type: "clock"}
	right := FilterLayer{Type: "clock"}
	if left != right {
		t.Fatal("filter layers must remain comparable")
	}
	const document = `id: animated
layers:
  - type: text
    text: 运行状态
    anchor: center
    keyframes:
      offset_ms: 250
      loops: 3
      frames:
        - {at_ms: 0, x: 0.1, y: 0.2, opacity: 0, ease: in_out}
        - {at_ms: 1000, x: 0.8, opacity: 1, ease: bezier, bezier: {y1: 0, y2: 85}}
        - {at_ms: 1500, y: 0.6}
  - type: image
    file: logo.png
    keyframes:
      frames:
        - {at_ms: 0, scale: 1, rotation: 0, ease: bezier, bezier: {x1: 0, x2: 80, y1: 10, y2: 90}}
        - {at_ms: 1000, scale: 2.5, rotation: 90}
`
	var filter Filter
	if err := yaml.Unmarshal([]byte(document), &filter); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFilter(filter); err != nil {
		t.Fatal(err)
	}
	if filter.Layers[0].Keyframes.OffsetMS != 250 {
		t.Fatalf("animation offset changed during YAML decoding: %+v", filter.Layers[0].Keyframes)
	}
	encoded, err := json.Marshal(filter)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip Filter
	if err := json.Unmarshal(encoded, &roundtrip); err != nil || !reflect.DeepEqual(roundtrip, filter) {
		t.Fatalf("keyframes changed in JSON round trip: %v", err)
	}
	animation := roundtrip.Layers[0].Keyframes
	if animation.Loops != 3 || len(animation.Frames) != 3 || *animation.Frames[0].Opacity != 0 || animation.Frames[2].X != nil {
		t.Fatalf("keyframe values and omitted properties changed: %+v", animation)
	}
	if animation.Frames[1].Bezier == nil || *animation.Frames[1].Bezier != (KeyframeBezier{Y1: 0, Y2: 85}) {
		t.Fatal("custom curve changed during YAML/JSON round trip")
	}
	imageAnimation := roundtrip.Layers[1].Keyframes
	if c := imageAnimation.Frames[0].Bezier; c == nil || c.X1 == nil || c.X2 == nil || *c.X1 != 0 || *c.X2 != 80 {
		t.Fatal("explicit horizontal control points lost in round trip")
	}
	if imageAnimation == nil || imageAnimation.Frames[1].Scale == nil || *imageAnimation.Frames[1].Scale != 2.5 ||
		imageAnimation.Frames[1].Rotation == nil || *imageAnimation.Frames[1].Rotation != 90 {
		t.Fatalf("image transform animation changed during YAML/JSON round trip: %+v", imageAnimation)
	}
}

func TestLayerKeyframesEnforceBoundsAndProtectPrivacy(t *testing.T) {
	valid := func() *LayerKeyframes {
		return &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, X: new(0.0)}, {AtMS: 1000, X: new(1.0)}}}
	}
	for _, kind := range []string{"text", "clock", "image", "crop"} {
		for _, ease := range []string{"", "linear", "in", "out", "in_out"} {
			layer := FilterLayer{Type: kind, Keyframes: valid()}
			layer.Keyframes.Frames[0].Ease = ease
			if kind == "text" {
				layer.Text = "状态"
			}
			if kind == "image" {
				layer.File = "logo.png"
			}
			if kind == "crop" {
				layer.Width, layer.Height = 16, 16
			}
			if err := ValidateFilter(Filter{ID: "animated", Layers: []FilterLayer{layer}}); err != nil {
				t.Errorf("valid %s keyframes with %q ease were rejected: %v", kind, ease, err)
			}
		}
	}
	for _, kind := range []string{"mask", "mosaic", "blur", "box", "rotate", "hflip", "vflip", "eq", "sharpen", "denoise", "dehaze"} {
		for _, disabled := range []bool{false, true} {
			layer := FilterLayer{Type: kind, Width: 16, Height: 16, Angle: 90, Disabled: disabled, Keyframes: valid()}
			if err := ValidateFilter(Filter{ID: "animated", Layers: []FilterLayer{layer}}); err == nil {
				t.Errorf("accepted animation on %s layer, disabled=%v", kind, disabled)
			}
		}
	}
	for _, test := range []struct {
		name   string
		change func(*LayerKeyframes)
	}{
		{"negative loops", func(k *LayerKeyframes) { k.Loops = -1 }},
		{"too many loops", func(k *LayerKeyframes) { k.Loops = 101 }},
		{"negative offset", func(k *LayerKeyframes) { k.OffsetMS = -1 }},
		{"too long offset", func(k *LayerKeyframes) { k.OffsetMS = 3600001 }},
		{"no frames", func(k *LayerKeyframes) { k.Frames = nil }},
		{"one frame", func(k *LayerKeyframes) { k.Frames = k.Frames[:1] }},
		{"too many frames", func(k *LayerKeyframes) { k.Frames = make([]LayerKeyframe, 33) }},
		{"nonzero start", func(k *LayerKeyframes) { k.Frames[0].AtMS = 1 }},
		{"negative start", func(k *LayerKeyframes) { k.Frames[0].AtMS = -1 }},
		{"duplicate times", func(k *LayerKeyframes) { k.Frames[1].AtMS = 0 }},
		{"decreasing times", func(k *LayerKeyframes) { k.Frames = append(k.Frames, LayerKeyframe{AtMS: 500, X: new(0.5)}) }},
		{"too long", func(k *LayerKeyframes) { k.Frames[1].AtMS = 3600001 }},
		{"empty properties", func(k *LayerKeyframes) { k.Frames[1].X = nil }},
		{"negative x", func(k *LayerKeyframes) { k.Frames[0].X = new(-0.1) }},
		{"large y", func(k *LayerKeyframes) { k.Frames[1].Y = new(1.1) }},
		{"nan x", func(k *LayerKeyframes) { k.Frames[0].X = new(math.NaN()) }},
		{"infinite y", func(k *LayerKeyframes) { k.Frames[0].Y = new(math.Inf(1)) }},
		{"negative infinite opacity", func(k *LayerKeyframes) { k.Frames[0].Opacity = new(math.Inf(-1)) }},
		{"large opacity", func(k *LayerKeyframes) { k.Frames[0].Opacity = new(1.001) }},
		{"unknown ease", func(k *LayerKeyframes) { k.Frames[0].Ease = "custom" }},
		{"partial time controls", func(k *LayerKeyframes) {
			k.Frames[0].Ease, k.Frames[0].Bezier = "bezier", &KeyframeBezier{X1: new(1)}
		}},
		{"reverse time controls", func(k *LayerKeyframes) {
			k.Frames[0].Ease, k.Frames[0].Bezier = "bezier", &KeyframeBezier{X1: new(88), X2: new(55)}
		}},
		{"missing bezier controls", func(k *LayerKeyframes) { k.Frames[0].Ease = "bezier" }},
		{"unused bezier controls", func(k *LayerKeyframes) { k.Frames[0].Bezier = &KeyframeBezier{Y1: 0, Y2: 100} }},
		{"reversed bezier controls", func(k *LayerKeyframes) {
			k.Frames[0].Ease, k.Frames[0].Bezier = "bezier", &KeyframeBezier{Y1: 75, Y2: 25}
		}},
		{"negative bezier control", func(k *LayerKeyframes) {
			k.Frames[0].Ease, k.Frames[0].Bezier = "bezier", &KeyframeBezier{Y1: -1, Y2: 100}
		}},
		{"overshooting bezier control", func(k *LayerKeyframes) {
			k.Frames[0].Ease, k.Frames[0].Bezier = "bezier", &KeyframeBezier{Y1: 0, Y2: 101}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			animation := valid()
			test.change(animation)
			if err := ValidateFilter(Filter{ID: "animated", Layers: []FilterLayer{{Type: "clock", Keyframes: animation}}}); err == nil {
				t.Fatal("accepted invalid keyframe animation")
			}
		})
	}
	if err := ValidateFilter(Filter{ID: "text-scale", Layers: []FilterLayer{{Type: "text", Text: "test", Keyframes: &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, Scale: new(1.0)}, {AtMS: 1000, Scale: new(2.0)}}}}}}); err == nil {
		t.Fatal("accepted image-only scale animation on text")
	}
	if err := ValidateFilter(Filter{ID: "crop-opacity", Layers: []FilterLayer{{Type: "crop", Width: 16, Height: 16, Keyframes: &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, Opacity: new(1.0)}, {AtMS: 1000, Opacity: new(0.0)}}}}}}); err == nil {
		t.Fatal("accepted opacity animation on crop")
	}
	for _, value := range []float64{0.1, 1, 4} {
		animation := &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, Scale: new(value)}, {AtMS: 1000, Scale: new(value)}}}
		if err := ValidateFilter(Filter{ID: "image-scale", Layers: []FilterLayer{{Type: "image", File: "logo.png", Keyframes: animation}}}); err != nil {
			t.Errorf("rejected valid scale %v: %v", value, err)
		}
	}
	for _, value := range []float64{-360, 0, 360} {
		animation := &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, Rotation: new(value)}, {AtMS: 1000, Rotation: new(value)}}}
		if err := ValidateFilter(Filter{ID: "image-rotation", Layers: []FilterLayer{{Type: "image", File: "logo.png", Keyframes: animation}}}); err != nil {
			t.Errorf("rejected valid rotation %v: %v", value, err)
		}
	}
	for _, value := range []float64{0.09, 4.01, math.NaN(), math.Inf(1)} {
		animation := &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, Scale: new(1.0)}, {AtMS: 1000, Scale: new(value)}}}
		if err := ValidateFilter(Filter{ID: "bad-image-scale", Layers: []FilterLayer{{Type: "image", File: "logo.png", Keyframes: animation}}}); err == nil {
			t.Errorf("accepted invalid image scale %v", value)
		}
	}
	for _, value := range []float64{-361, 361, math.NaN(), math.Inf(-1)} {
		animation := &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, Rotation: new(0.0)}, {AtMS: 1000, Rotation: new(value)}}}
		if err := ValidateFilter(Filter{ID: "bad-image-rotation", Layers: []FilterLayer{{Type: "image", File: "logo.png", Keyframes: animation}}}); err == nil {
			t.Errorf("accepted invalid image rotation %v", value)
		}
	}
	maximal := &LayerKeyframes{Loops: 100, Frames: make([]LayerKeyframe, 32)}
	for i := range maximal.Frames {
		maximal.Frames[i] = LayerKeyframe{AtMS: i * 3600000 / 31, X: new(float64(i) / 31)}
	}
	if err := ValidateFilter(Filter{ID: "maximal", Layers: []FilterLayer{{Type: "clock", Keyframes: maximal}}}); err != nil {
		t.Fatalf("maximum bounded animation was rejected: %v", err)
	}
}

func TestFullFrameImageLayerValidationAndMaskOrdering(t *testing.T) {
	filter := Filter{ID: "background", Layers: []FilterLayer{{Type: "image", File: "background.png", FullFrame: true}}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("valid background image was rejected: %v", err)
	}
	invalid := []FilterLayer{
		{Type: "image", File: "background.png", FullFrame: true, Width: 64},
		{Type: "image", File: "background.png", FullFrame: true, Anchor: "center"},
		{Type: "image", File: "background.png", FullFrame: true, XPercent: new(0.0)},
		{Type: "image", File: "background.png", FullFrame: true, Opacity: new(0.5)},
		{Type: "image", File: "background.png", FullFrame: true, Keyframes: &LayerKeyframes{Frames: []LayerKeyframe{{AtMS: 0, X: new(0.0)}, {AtMS: 10, X: new(1.0)}}}},
		{Type: "mask", FullFrame: true, X: 1},
	}
	for _, layer := range invalid {
		if err := ValidateFilter(Filter{ID: "invalid", Layers: []FilterLayer{layer}}); err == nil {
			t.Errorf("accepted invalid full_frame layer %+v", layer)
		}
	}
	filter.Layers = []FilterLayer{{Type: "mask", FullFrame: true}, {Type: "image", File: "background.png", FullFrame: true}}
	if err := ValidateFilter(filter); err == nil {
		t.Fatal("accepted a full-frame image after a privacy mask")
	}
	filter.Layers = []FilterLayer{{Type: "image", File: "background.png", FullFrame: true}, {Type: "mask", FullFrame: true}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("rejected a privacy mask following a full-frame image: %v", err)
	}
	filter.Layers = []FilterLayer{{Type: "mask", FullFrame: true}}
	filter.DirectorScenes = []DirectorScene{{ID: "background", Audio: "camera", Layers: []FilterLayer{{Type: "image", File: "background.png", FullFrame: true}}}}
	if err := ValidateFilter(filter); err == nil {
		t.Fatal("accepted a director background that replaces a baseline privacy mask")
	}
	filter.Layers = nil
	filter.DirectorScenes[0].Layers = []FilterLayer{{Type: "image", File: "background.png", FullFrame: true}, {Type: "mask", FullFrame: true}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("rejected a director privacy mask after its background: %v", err)
	}
	filter.Layers = nil
	filter.DirectorScenes = []DirectorScene{
		{ID: "background", Audio: "camera", Layers: []FilterLayer{{Type: "image", File: "background.png", FullFrame: true}}},
		{ID: "mask", Audio: "camera", Layers: []FilterLayer{{Type: "mask", FullFrame: true}}},
	}
	if err := ValidateFilter(filter); err == nil {
		t.Fatal("accepted director overlays whose arbitration could place a mask before a background")
	}
}

func TestFullFrameVideoSceneLayerValidationAndMaskOrdering(t *testing.T) {
	filter := Filter{ID: "insert", Layers: []FilterLayer{{Type: "video", File: "clip.mp4", FullFrame: true}}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("valid local MP4 scene layer rejected: %v", err)
	}
	for _, layer := range []FilterLayer{
		{Type: "video", File: "clip.mp4"},
		{Type: "video", File: "https://example.invalid/clip.mp4", FullFrame: true},
		{Type: "video", File: "clip.mov", FullFrame: true},
		{Type: "video", File: "clip.mp4", FullFrame: true, Opacity: new(0.5)},
	} {
		filter.Layers = []FilterLayer{layer}
		if err := ValidateFilter(filter); err == nil {
			t.Errorf("accepted invalid video layer %+v", layer)
		}
	}
	filter.Layers = []FilterLayer{{Type: "video", File: "clip.mp4", FullFrame: true}, {Type: "mask", X: 20, Y: 20, Width: 40, Height: 30}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("video followed by a privacy mask rejected: %v", err)
	}
	filter.Layers = []FilterLayer{{Type: "mask", X: 20, Y: 20, Width: 40, Height: 30}, {Type: "video", File: "clip.mp4", FullFrame: true}}
	if err := ValidateFilter(filter); err == nil {
		t.Fatal("video after a privacy mask was accepted")
	}
	filter.Layers = []FilterLayer{{Type: "video", File: "a.mp4", FullFrame: true}}
	filter.DirectorScenes = []DirectorScene{{ID: "other", Layers: []FilterLayer{{Type: "video", File: "b.mp4", FullFrame: true}}}}
	if err := ValidateFilter(filter); err == nil {
		t.Fatal("multiple video inputs were accepted for one rendition")
	}
}
