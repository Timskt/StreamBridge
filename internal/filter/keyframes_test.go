//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func animationLogo(t testing.TB, alpha uint8) {
	t.Helper()
	directory := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	logo := image.NewNRGBA(image.Rect(0, 0, 16, 12))
	for y := range 12 {
		for x := range 16 {
			logo.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: alpha})
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, logo); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "animated.png"), data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkAnimatedImageTransform4K(b *testing.B) {
	animationLogo(b, 255)
	input := sample(b, media.CodecH264, "3840x2160", 10, 0, 10)
	base := config.Filter{ID: "benchmark-static", FPS: 10, BitrateKbps: 2500,
		Layers: []config.FilterLayer{{Type: "mask", FullFrame: true},
			{Type: "image", File: "animated.png", Width: 320, Height: 180, X: 1920, Y: 1080, Anchor: "center"}}}
	animated := base
	animated.ID = "benchmark-animated"
	animated.Layers = append([]config.FilterLayer(nil), base.Layers...)
	animated.Layers[1].Keyframes = &config.LayerKeyframes{Frames: []config.LayerKeyframe{
		{AtMS: 0, Scale: new(1.0), Rotation: new(0.0)},
		{AtMS: 900, Scale: new(1.5), Rotation: new(45.0)},
	}}
	for _, test := range []struct {
		name string
		spec config.Filter
	}{{name: "static-image", spec: base}, {name: "animated-scale-rotate", spec: animated}} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				output := applyFilter(b, test.spec, input)
				if len(output) != len(input) {
					b.Fatalf("image transform changed output frame count: got %d want %d", len(output), len(input))
				}
			}
		})
	}
}

func retimeAnimation(units []media.AccessUnit, origin int64, timestamps ...int64) []media.AccessUnit {
	result := make([]media.AccessUnit, len(timestamps))
	for i, timestamp := range timestamps {
		result[i] = units[i%len(units)]
		result[i].PTS90k, result[i].DTS90k = origin+timestamp, origin+timestamp
	}
	return result
}

func animationBounds(frame []byte, width, height int) image.Rectangle {
	bounds := image.Rectangle{Min: image.Pt(width, height), Max: image.Pt(0, 0)}
	for y := range height {
		for x := range width {
			if frame[y*width+x] > 100 {
				bounds.Min.X, bounds.Min.Y = min(bounds.Min.X, x), min(bounds.Min.Y, y)
				bounds.Max.X, bounds.Max.Y = max(bounds.Max.X, x+1), max(bounds.Max.Y, y+1)
			}
		}
	}
	return bounds
}

func TestAnimatedImagePositionsEaseAndFiniteLoops(t *testing.T) {
	animationLogo(t, 255)
	timestamps := []int64{0, 22500, 45000, 67500, 90000, 112500, 135000, 157500, 180000, 202500}
	input := retimeAnimation(chart(t), 0, timestamps...)
	for _, test := range []struct {
		ease    string
		factors []float64
		bezier  *config.KeyframeBezier
	}{
		{"linear", []float64{0, 0.25, 0.5, 0.75, 0, 0.25, 0.5, 0.75, 1, 1}, nil},
		{"in", []float64{0, 0.0625, 0.25, 0.5625, 0, 0.0625, 0.25, 0.5625, 1, 1}, nil},
		{"out", []float64{0, 0.4375, 0.75, 0.9375, 0, 0.4375, 0.75, 0.9375, 1, 1}, nil},
		{"in_out", []float64{0, 0.125, 0.5, 0.875, 0, 0.125, 0.5, 0.875, 1, 1}, nil},
		{"bezier", []float64{0, 0.184375, 0.4625, 0.759375, 0, 0.184375, 0.4625, 0.759375, 1, 1}, &config.KeyframeBezier{Y1: 15, Y2: 75}},
		// x=t^3, y=1-(1-t)^3. The time axis has a flat endpoint.
		{"bezier", []float64{0, .94933, .99122, .99924, 0, .94933, .99122, .99924, 1, 1}, &config.KeyframeBezier{X1: new(0), X2: new(0), Y1: 100, Y2: 100}},
	} {
		t.Run(test.ease, func(t *testing.T) {
			layer := config.FilterLayer{Type: "image", File: "animated.png", Keyframes: &config.LayerKeyframes{Loops: 2, Frames: []config.LayerKeyframe{
				{AtMS: 0, X: new(1.0 / 12), Y: new(0.125), Ease: test.ease, Bezier: test.bezier},
				{AtMS: 1000, X: new(0.75), Y: new(0.625)},
			}}}
			spec := config.Filter{ID: "animation", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
			output := applyFilter(t, spec, input)
			if len(output) != len(input) {
				t.Fatalf("animation produced %d pictures for %d input pictures", len(output), len(input))
			}
			pixels := decodePictures(t, output, chartW, chartH)
			for i, factor := range test.factors {
				frame := pixels[i*chartW*chartH*3/2:]
				bounds := animationBounds(frame, chartW, chartH)
				wantX, wantY := 16+128*factor, 16+64*factor
				if math.Abs(float64(bounds.Min.X)-wantX) > 2 || math.Abs(float64(bounds.Min.Y)-wantY) > 2 || bounds.Dx() < 14 || bounds.Dy() < 10 {
					t.Errorf("picture %d at %d: image bounds %v, want origin (%.2f,%.2f)", i, timestamps[i], bounds, wantX, wantY)
				}
				if output[i].PTS90k != timestamps[i] || output[i].DTS90k != timestamps[i] {
					t.Errorf("animation changed presentation timing on picture %d: %d/%d", i, output[i].PTS90k, output[i].DTS90k)
				}
			}
		})
	}
}

func TestAnimatedOpacityRendersOnImagesTextAndClocks(t *testing.T) {
	animationLogo(t, 255)
	input := retimeAnimation(chart(t), 0, 0, 22500, 45000, 67500, 90000, 180000)
	for _, kind := range []string{"image", "text", "clock"} {
		t.Run(kind, func(t *testing.T) {
			layer := config.FilterLayer{Type: kind, X: 24, Y: 24, Size: 16, Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
				{AtMS: 0, Opacity: new(0.0)}, {AtMS: 1000, Opacity: new(1.0)},
			}}}
			factors := []float64{0, 0.25, 0.5, 0.75, 1, 1}
			if kind == "image" {
				layer.File = "animated.png"
				layer.Keyframes.Frames[0].Ease = "bezier"
				layer.Keyframes.Frames[0].Bezier = &config.KeyframeBezier{X1: new(0), X2: new(0), Y1: 0, Y2: 100}
				for i, t := range factors {
					u := math.Cbrt(t)
					factors[i] = u * u * (3 - 2*u)
				}
			}
			if kind == "text" {
				layer.Text = "状态 ON"
			}
			spec := config.Filter{ID: "fade", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
			output := applyFilter(t, spec, input)
			if len(output) != len(input) {
				t.Fatalf("opacity animation changed frame count: %d", len(output))
			}
			pixels := decodePictures(t, output, chartW, chartH)
			peaks := make([]int, len(output))
			for i := range output {
				frame := pixels[i*chartW*chartH*3/2:][:chartW*chartH]
				for _, value := range frame {
					peaks[i] = max(peaks[i], int(value))
				}
			}
			if peaks[4] < 200 {
				t.Fatalf("fully opaque layer did not render: %v", peaks)
			}
			for i, alpha := range factors {
				want := 16 + float64(peaks[4]-16)*alpha
				if math.Abs(float64(peaks[i])-want) > 12 {
					t.Errorf("picture %d peak luma %d, want %.1f for opacity %.2f", i, peaks[i], want, alpha)
				}
			}
		})
	}
}

func TestAnimatedImageOpacityRetainsPNGAlphaAndPrivacyMask(t *testing.T) {
	animationLogo(t, 128)
	input := retimeAnimation(chart(t), 0, 0, 45000, 90000, 180000)
	layer := config.FilterLayer{Type: "image", File: "animated.png", X: 32, Y: 24, Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
		{AtMS: 0, Opacity: new(0.0)}, {AtMS: 1000, Opacity: new(1.0)},
	}}}
	spec := config.Filter{ID: "png", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
	output := applyFilter(t, spec, input)
	if len(output) != len(input) {
		t.Fatal("PNG alpha animation changed frame count")
	}
	pixels := decodePictures(t, output, chartW, chartH)
	for i, opacity := range []float64{0, 0.5, 1, 1} {
		frame := pixels[i*chartW*chartH*3/2:]
		checkPixel(t, frame, chartW, 38, 28, int(16+219*128.0/255*opacity))
		checkPixel(t, frame, chartW, 100, 100, 16)
	}
	// A later privacy layer also retains its original ordering and coverage.
	spec.Layers = append(spec.Layers, config.FilterLayer{Type: "mask", Width: 64, Height: 64})
	covered := decodePictures(t, applyFilter(t, spec, input), chartW, chartH)
	for i := range output {
		checkPixel(t, covered[i*chartW*chartH*3/2:], chartW, 38, 28, 16)
	}
}

func TestAnimatedNormalizedCoordinatesFollowCropRotationAndResolution(t *testing.T) {
	animationLogo(t, 255)
	for _, test := range []struct {
		name          string
		size          string
		width, height int
		scale         int
		prefix        []config.FilterLayer
	}{
		{name: "320x240", size: "320x240", width: 320, height: 240, scale: 1},
		{name: "640x360", size: "640x360", width: 640, height: 360, scale: 1},
		{name: "crop", size: "320x240", width: 160, height: 96, scale: 1, prefix: []config.FilterLayer{{Type: "crop", X: 32, Y: 32, Width: 160, Height: 96}}},
		{name: "rotation", size: "320x240", width: 240, height: 320, scale: 1, prefix: []config.FilterLayer{{Type: "rotate", Angle: 90}}},
		{name: "output scale", size: "320x240", width: 640, height: 480, scale: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := retimeAnimation(sample(t, media.CodecH264, test.size, 4, 0, 10), 0, 0, 45000, 90000, 180000)
			layers := append(test.prefix, config.FilterLayer{Type: "mask", FullFrame: true}, config.FilterLayer{
				Type: "image", File: "animated.png", Anchor: "center", Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
					{AtMS: 0, X: new(0.25), Y: new(0.25)}, {AtMS: 1000, X: new(0.75), Y: new(0.75)},
				}},
			})
			spec := config.Filter{ID: "geometry", Layers: layers}
			if test.scale != 1 {
				spec.Width, spec.Height = test.width, test.height
			}
			output := applyFilter(t, spec, input)
			if len(output) != len(input) {
				t.Fatalf("normalized animation changed frame count: %d", len(output))
			}
			pixels := decodePictures(t, output, test.width, test.height)
			for i, position := range []float64{0.25, 0.5, 0.75, 0.75} {
				bounds := animationBounds(pixels[i*test.width*test.height*3/2:], test.width, test.height)
				x, y := float64(bounds.Min.X+bounds.Max.X)/2, float64(bounds.Min.Y+bounds.Max.Y)/2
				if math.Abs(x-float64(test.width)*position) > 2*float64(test.scale) || math.Abs(y-float64(test.height)*position) > 2*float64(test.scale) {
					t.Errorf("picture %d bounds %v, want normalized center %.2f in %dx%d", i, bounds, position, test.width, test.height)
				}
			}
		})
	}
}

func TestAnimatedTimelineUsesExtendedPTSAtLowFrameRates(t *testing.T) {
	animationLogo(t, 255)
	chart := chart(t)
	timestamps := []int64{0, 180000, 360000, 540000}
	for _, origin := range []int64{0, 1<<32 - 90000, 1<<33 - 90000} {
		t.Run(fmt.Sprint(origin), func(t *testing.T) {
			input := retimeAnimation(chart, origin, timestamps...)
			layer := config.FilterLayer{Type: "image", File: "animated.png", Y: 24, Keyframes: &config.LayerKeyframes{Loops: 3, Frames: []config.LayerKeyframe{
				{AtMS: 0, X: new(1.0 / 12)}, {AtMS: 1000, X: new(0.75)},
			}}}
			spec := config.Filter{ID: "lowfps", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
			output := applyFilter(t, spec, input)
			if len(output) != len(timestamps) {
				t.Fatalf("low-frame-rate animation duplicated or dropped pictures: %d", len(output))
			}
			pixels := decodePictures(t, output, chartW, chartH)
			for i, wantX := range []int{16, 16, 144, 144} {
				bounds := animationBounds(pixels[i*chartW*chartH*3/2:], chartW, chartH)
				if math.Abs(float64(bounds.Min.X-wantX)) > 2 || output[i].PTS90k != timestamps[i] {
					t.Errorf("picture %d at origin %d has bounds %v and PTS %d, want x=%d PTS=%d", i, origin, bounds, output[i].PTS90k, wantX, timestamps[i])
				}
			}
		})
	}
}

func TestAnimatedTracksCanStartOnSharedSceneTimeline(t *testing.T) {
	animationLogo(t, 255)
	timestamps := []int64{0, 45000, 135000, 180000}
	input := retimeAnimation(chart(t), 0, timestamps...)
	layer := config.FilterLayer{Type: "image", File: "animated.png", Y: 24, Keyframes: &config.LayerKeyframes{
		OffsetMS: 1000,
		Frames:   []config.LayerKeyframe{{AtMS: 0, X: new(1.0 / 12)}, {AtMS: 1000, X: new(0.75)}},
	}}
	spec := config.Filter{ID: "offset", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
	output := applyFilter(t, spec, input)
	if len(output) != len(timestamps) {
		t.Fatalf("timeline offset changed frame count: %d", len(output))
	}
	pixels := decodePictures(t, output, chartW, chartH)
	for index, wantX := range []int{16, 16, 80, 144} {
		bounds := animationBounds(pixels[index*chartW*chartH*3/2:], chartW, chartH)
		if math.Abs(float64(bounds.Min.X-wantX)) > 2 || output[index].PTS90k != timestamps[index] {
			t.Errorf("track picture %d at %d has bounds %v and PTS %d, want x=%d", index, timestamps[index], bounds, output[index].PTS90k, wantX)
		}
	}
}

func TestAnimationFrameRateRespectsInputAndOutputCaps(t *testing.T) {
	for _, test := range []struct {
		input float64
		cap   int
		want  string
	}{
		{input: 25, want: "25.000000"},
		{input: 120, cap: 10, want: "10.000000"},
		{cap: 30, want: "30.000000"},
		{want: "25.000000"},
		{input: 250, want: "240.000000"},
		{input: 29.970029, want: "29.970029"},
		{input: 0.5, want: "0.500000"},
		{input: math.NaN(), cap: 12, want: "12.000000"},
		{input: 3, cap: 60, want: "3.000000"},
	} {
		if got := animationFrameRate(test.input, test.cap); got != test.want {
			t.Errorf("input %v FPS with cap %d produced animation rate %s, want %s", test.input, test.cap, got, test.want)
		}
	}
}

func TestAnimatedImageUsesFilteredOutputFrameRateWithoutPTSDrift(t *testing.T) {
	animationLogo(t, 255)
	timestamps := make([]int64, 20)
	for index := range timestamps {
		timestamps[index] = int64(index) * 9000
	}
	input := retimeAnimation(chart(t), 0, timestamps...)
	layer := config.FilterLayer{Type: "image", File: "animated.png", Width: 16, Height: 12, Anchor: "center",
		X: chartW / 2, Y: chartH / 2, Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
			{AtMS: 0, Scale: new(1.0)},
			{AtMS: 1000, Scale: new(2.0)},
		}}}
	spec := config.Filter{ID: "output-frame-rate", Width: chartW, Height: chartH, FPS: 5,
		Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
	output := applyFilter(t, spec, input)
	if len(output) != 10 {
		t.Fatalf("output FPS cap produced %d pictures from 20 input frames, want 10", len(output))
	}
	pixels := decodePictures(t, output, chartW, chartH)
	firstBounds := animationBounds(pixels[:chartW*chartH*3/2], chartW, chartH)
	lastBounds := animationBounds(pixels[(len(output)-1)*chartW*chartH*3/2:], chartW, chartH)
	if firstBounds.Dx() < 14 || lastBounds.Dx() < firstBounds.Dx()+5 {
		t.Fatalf("animation did not advance on the 5 FPS filtered output timeline: first %v, last %v", firstBounds, lastBounds)
	}
	for index, unit := range output {
		if unit.PTS90k != int64(index)*18000 || unit.DTS90k != unit.PTS90k {
			t.Errorf("output frame %d has PTS/DTS %d/%d, want %d", index, unit.PTS90k, unit.DTS90k, int64(index)*18000)
		}
	}
}

func TestAnimatedImageScaleAndRotationPreservePTSAndPrivacyOrder(t *testing.T) {
	animationLogo(t, 255)
	timestamps := []int64{0, 45000, 90000, 135000}
	input := retimeAnimation(chart(t), 0, timestamps...)
	layer := config.FilterLayer{Type: "image", File: "animated.png", X: chartW / 2, Y: chartH / 2,
		Width: 16, Height: 12, Anchor: "center", Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
			{AtMS: 0, Scale: new(1.0), Rotation: new(0.0)},
			{AtMS: 1000, Scale: new(4.0), Rotation: new(90.0)},
		}}}
	spec := config.Filter{ID: "animated-image-transform", Width: chartW, Height: chartH,
		Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, layer}}
	output := applyFilter(t, spec, input)
	if len(output) != len(timestamps) {
		t.Fatalf("image transform changed frame count: got %d want %d", len(output), len(timestamps))
	}
	pixels := decodePictures(t, output, chartW, chartH)
	want := []image.Point{{16, 12}, {50, 50}, {56, 72}, {56, 72}}
	for index := range timestamps {
		frame := pixels[index*chartW*chartH*3/2:]
		bounds := animationBounds(frame, chartW, chartH)
		if math.Abs(float64(bounds.Dx()-want[index].X)) > 5 || math.Abs(float64(bounds.Dy()-want[index].Y)) > 5 {
			t.Errorf("picture %d at PTS %d has image bounds %v, want about %v", index, output[index].PTS90k, bounds, want[index])
		}
		if output[index].PTS90k != timestamps[index] || output[index].DTS90k != timestamps[index] {
			t.Errorf("image transform changed timestamps on picture %d: PTS/DTS=%d/%d want %d", index, output[index].PTS90k, output[index].DTS90k, timestamps[index])
		}
	}
	overlarge := layer
	overlarge.Width, overlarge.Height = chartW*2, chartH*2
	bounded := applyFilter(t, config.Filter{ID: "bounded-image-transform", Width: chartW, Height: chartH,
		Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, overlarge}}, input)
	boundedPixels := decodePictures(t, bounded, chartW, chartH)
	for index := range timestamps {
		bounds := animationBounds(boundedPixels[index*chartW*chartH*3/2:], chartW, chartH)
		if bounds.Dx() > chartW || bounds.Dy() > chartH {
			t.Errorf("transformed image exceeded output canvas on picture %d: %v", index, bounds)
		}
	}
}

func TestAnimatedCropPanMovesWithinFixedOutputAndRetainsMask(t *testing.T) {
	timestamps := []int64{0, 45000, 90000}
	input := retimeAnimation(chart(t), 0, timestamps...)
	crop := config.FilterLayer{Type: "crop", Width: 48, Height: 48, Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
		{AtMS: 0, X: new(0.0), Y: new(0.0)},
		{AtMS: 1000, X: new(1.0), Y: new(1.0)},
	}}}
	spec := config.Filter{ID: "animated-crop", Width: 48, Height: 48, Layers: []config.FilterLayer{crop}}
	output := applyFilter(t, spec, input)
	if len(output) != len(timestamps) {
		t.Fatalf("crop pan changed frame count: got %d want %d", len(output), len(timestamps))
	}
	pixels := decodePictures(t, output, 48, 48)
	center := []byte{pixels[24*48+24], pixels[48*48*3/2+24*48+24], pixels[2*48*48*3/2+24*48+24]}
	if center[0] > 70 || center[1] < 75 || center[1] > 170 || center[2] < 180 {
		t.Fatalf("animated crop did not move through source detail: center luma values=%v", center)
	}
	for index := range timestamps {
		if output[index].PTS90k != timestamps[index] || output[index].DTS90k != timestamps[index] {
			t.Errorf("crop pan changed timestamps on picture %d: PTS/DTS=%d/%d", index, output[index].PTS90k, output[index].DTS90k)
		}
	}
	protected := spec
	protected.ID = "animated-crop-mask"
	protected.Layers = append(protected.Layers, config.FilterLayer{Type: "mask", FullFrame: true})
	masked := applyFilter(t, protected, input)
	maskedPixels := decodePictures(t, masked, 48, 48)
	for index := range timestamps {
		if luma := maskedPixels[index*48*48*3/2+24*48+24]; luma > 24 {
			t.Errorf("animated crop exposed an unmasked pixel on picture %d: luma %d", index, luma)
		}
	}
}

func TestAnimatedTimelinePhaseResetsOnFilterWorkerRestart(t *testing.T) {
	animationLogo(t, 255)
	chart := chart(t)
	layer := config.FilterLayer{Type: "image", File: "animated.png", Y: 24, Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
		{AtMS: 0, X: new(1.0 / 12)}, {AtMS: 1000, X: new(0.75)},
	}}}
	spec := config.Filter{ID: "restart", Layers: []config.FilterLayer{layer}}
	firstRun := retimeAnimation(chart, 0, 0, 90000)
	secondRun := retimeAnimation(chart, 900000, 900000, 990000)
	first := applyFilter(t, spec, firstRun)
	second := applyFilter(t, spec, secondRun)
	if len(first) != 2 || len(second) != 2 {
		t.Fatalf("restart changed picture counts: first %d, second %d", len(first), len(second))
	}
	firstPixels, secondPixels := decodePictures(t, first, chartW, chartH), decodePictures(t, second, chartW, chartH)
	for name, pixels := range map[string][]byte{"initial run": firstPixels, "restarted run": secondPixels} {
		frame := pixels[:chartW*chartH*3/2]
		if frame[24*chartW+16] < 200 || frame[24*chartW+144] > 110 {
			t.Errorf("%s did not begin at the first keyframe position: pixels %d and %d", name, frame[24*chartW+16], frame[24*chartW+144])
		}
	}
	if first[0].PTS90k != 0 || second[0].PTS90k != 0 || first[1].PTS90k != 90000 || second[1].PTS90k != 90000 {
		t.Fatalf("relative animation timeline changed output timestamps: %d/%d and %d/%d", first[0].PTS90k, first[1].PTS90k, second[0].PTS90k, second[1].PTS90k)
	}
}

func TestAnimatedTimelineContinuesPhaseAcrossFilterWorkerRestart(t *testing.T) {
	animationLogo(t, 255)
	chart := chart(t)
	layer := config.FilterLayer{Type: "image", File: "animated.png", Y: 24, Keyframes: &config.LayerKeyframes{Frames: []config.LayerKeyframe{
		{AtMS: 0, X: new(1.0 / 12)}, {AtMS: 1000, X: new(0.75)},
	}}}
	spec := config.Filter{ID: "resume", Layers: []config.FilterLayer{layer}}
	clock := NewAnimationClock()

	firstRun := retimeAnimation(chart, 0, 0, 90000)
	first := applyFilter(t, spec, firstRun, clock.Offset(firstRun[0].PTS90k))
	restarted := retimeAnimation(chart, 45000, 0, 45000)
	resumed := applyFilter(t, spec, restarted, clock.Offset(restarted[0].PTS90k))
	if len(first) != 2 || len(resumed) != 2 {
		t.Fatalf("worker restart changed picture counts: first %d, resumed %d", len(first), len(resumed))
	}
	wantX := int(float64(chartW) * (1.0/12 + (0.75-1.0/12)*0.5))
	frameLuma := func(units []media.AccessUnit, index, x, y int) byte {
		pixels := decodePictures(t, units, chartW, chartH)
		return pixels[index*chartW*chartH*3/2+y*chartW+x]
	}
	if frameLuma(first, 0, 16, 24) < 200 || frameLuma(first, 0, wantX, 24) > 110 {
		t.Fatal("initial worker did not render its image at the initial keyframe position")
	}
	if frameLuma(resumed, 0, wantX, 24) < 200 || frameLuma(resumed, 0, 16, 24) > 110 || frameLuma(resumed, 0, 144, 24) > 110 {
		t.Fatalf("animation phase reset after worker restart: desired midpoint x=%d was not rendered", wantX)
	}
	if first[0].PTS90k != 0 || resumed[0].PTS90k != 0 || resumed[1].PTS90k != 45000 {
		t.Fatalf("phase preservation changed encoded output timestamps: first=%d resumed=%d/%d", first[0].PTS90k, resumed[0].PTS90k, resumed[1].PTS90k)
	}

	clock.Reset()
	if got := clock.Offset(990000); got != 0 {
		t.Fatalf("new scene did not reset its animation phase: offset=%d", got)
	}
}

func TestAnimatedGraphRejectsUnsupportedLayersAndOptimizesConstantTracks(t *testing.T) {
	frames := &config.LayerKeyframes{Frames: []config.LayerKeyframe{{AtMS: 0, Opacity: new(0.5)}, {AtMS: 1000, Opacity: new(0.5)}}}
	info := videoInfo{codec: media.CodecH264, width: chartW, height: chartH, fps: 10}
	for _, kind := range []string{"mask", "box", "mosaic", "blur", "crop", "eq"} {
		spec := config.Filter{ID: "unsafe", Layers: []config.FilterLayer{{Type: kind, Width: 32, Height: 32, Keyframes: frames}}}
		if _, err := graph(spec, info, ""); err == nil {
			t.Errorf("graph accepted animation on %s layer", kind)
		}
	}
	spec := config.Filter{ID: "constant", Layers: []config.FilterLayer{{Type: "image", File: "animated.png", Keyframes: frames}}}
	chain, err := graph(spec, info, "")
	if err != nil || strings.Contains(chain, "blend=") || !strings.Contains(chain, "colorchannelmixer=aa=0.500000") {
		t.Fatalf("constant opacity track allocated a dynamic blend branch: %s, %v", chain, err)
	}
	for _, test := range []struct {
		alpha   float64
		threads string
	}{{0.5, "2"}, {1, "1"}} {
		frames.Frames[1].Opacity = new(test.alpha)
		graphText, err := graph(spec, info, "")
		if err != nil {
			t.Fatal(err)
		}
		args, err := arguments(spec, info, graphText)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(args, " "), "-filter_complex_threads "+test.threads+" ") {
			t.Fatalf("end opacity %v: want %s graph threads", test.alpha, test.threads)
		}
	}
	if value, _ := keyframeValue(spec.Layers[0], "x", 24, chartW, "t"); value != "" {
		t.Fatal("an omitted keyframe property replaced its static setting")
	}
}

func TestFullFrameImageFitsCanvasAndPreservesMasks(t *testing.T) {
	animationLogo(t, 128)
	input := sample(t, media.CodecH264, "320x180", 4, 0, 10)
	background := config.FilterLayer{Type: "image", File: "animated.png", FullFrame: true}
	for _, test := range []struct {
		name   string
		layers []config.FilterLayer
	}{
		{name: "contain and black letterbox", layers: []config.FilterLayer{background}},
		{name: "privacy masks after background", layers: []config.FilterLayer{background, {Type: "mask", X: 0, Y: 0, Width: 64, Height: 64}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec := config.Filter{ID: "background", Layers: test.layers}
			output := applyFilter(t, spec, input)
			if len(output) != len(input) {
				t.Fatalf("full-frame image produced %d pictures for %d input pictures", len(output), len(input))
			}
			pixels := decodePictures(t, output, 320, 180)
			frame := pixels[:320*180*3/2]
			checkPixel(t, frame, 320, 10, 90, 16)
			checkPixel(t, frame, 320, 310, 90, 16)
			checkPixel(t, frame, 320, 160, 90, 125)
			checkPixel(t, frame, 320, 160, 10, 125)
			if test.name == "privacy masks after background" {
				checkPixel(t, frame, 320, 20, 20, 16)
				checkPixel(t, frame, 320, 100, 90, 125)
			}
		})
	}
	unsafe := config.Filter{ID: "privacy", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, background}}
	if _, err := graph(unsafe, videoInfo{codec: media.CodecH264, width: 320, height: 180, fps: 10}, ""); err == nil {
		t.Fatal("FFmpeg graph accepted a background image that overlays a privacy mask")
	}
}

func BenchmarkLayerKeyframeGraph(b *testing.B) {
	for _, count := range []int{0, 2, 32} {
		b.Run(fmt.Sprintf("frames-%d", count), func(b *testing.B) {
			layer := config.FilterLayer{Type: "image", File: "animated.png"}
			if count > 0 {
				layer.Keyframes = &config.LayerKeyframes{Loops: 100, Frames: make([]config.LayerKeyframe, count)}
				for i := range layer.Keyframes.Frames {
					layer.Keyframes.Frames[i] = config.LayerKeyframe{AtMS: i * 1000, X: new(float64(i) / float64(count-1)), Y: new(0.5), Opacity: new(float64(i) / float64(count-1)), Ease: "in_out"}
				}
			}
			spec := config.Filter{ID: "benchmark", Layers: []config.FilterLayer{layer}}
			info := videoInfo{codec: media.CodecH264, width: 1920, height: 1080, fps: 25}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := graph(spec, info, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
