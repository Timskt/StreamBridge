//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
	"streambridge/internal/media"
)

func renderEnhanced(t *testing.T, spec config.Filter, input []media.AccessUnit, editAt int, next *config.Enhancement) ([]media.AccessUnit, *enhance.Status) {
	t.Helper()
	info, err := inspect(input[0], videoInfo{})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := graph(spec, info, "")
	if err != nil {
		t.Fatal(err)
	}
	out, stats, _ := renderEnhancementGraph(t, spec, info, chain, input, editAt, next)
	return out, stats
}

func renderEnhancementGraph(t testing.TB, spec config.Filter, info videoInfo, chain string, input []media.AccessUnit, editAt int, next *config.Enhancement) ([]media.AccessUnit, *enhance.Status, *os.ProcessState) {
	t.Helper()
	ff := ffmpeg(t)
	args, err := arguments(spec, info, chain)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), ff, args...)
	assets, err := prepareAssets(t.Context(), spec, false)
	if err != nil {
		t.Fatal(err)
	}
	defer assets.close()
	cmd.Dir, cmd.Env = assets.dir, childEnv()
	meter := enhance.New(spec.Enhancement)
	if assets.reference != nil {
		meter.SetReference(*assets.reference, time.Now())
	}
	mux, err := media.NewControlledDecoderMuxer(info.codec, info.width, info.height)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	for i, u := range input {
		u.PTS90k -= input[0].DTS90k
		u.DTS90k -= input[0].DTS90k
		if i == editAt {
			meter.Configure(next, time.Now())
		}
		if err := mux.WriteControlled(&raw, u, meter.Code()); err != nil {
			t.Fatal(err)
		}
	}
	cmd.Stdin = &raw
	var diagnostic errorLog
	cmd.Stderr = newEnhancementProbe(meter, &diagnostic, spec.Enhancement.AutoColor)
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("FFmpeg failed: %s (%v)", diagnostic.reason(), err)
	}
	var out []media.AccessUnit
	err = readVideo(bytes.NewReader(data), func(u media.AccessUnit) error { out = append(out, u); return nil })
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return out, meter.Snapshot(), cmd.ProcessState
}

func TestEnhancementZoneVisuals(t *testing.T) {
	input := chart(t)
	locations := []config.EnhancementZone{
		{Action: "shadows", Width: 25, Height: 50, Strength: 100, Feather: 30},
		{Action: "highlights", X: 75, Y: 50, Width: 25, Height: 50, Strength: 100},
		{Action: "detail", X: 35, Y: 30, Width: 30, Height: 40, Strength: 100},
		{Action: "original", X: 75, Width: 25, Height: 50, Strength: 100},
	}
	render := func(zones []config.EnhancementZone) []byte {
		spec := config.Filter{ID: "quality", Enhancement: &config.Enhancement{Mode: "manual", Strength: new(100), Gamma: 1.4, Zones: zones}, Layers: []config.FilterLayer{{Type: "mask", X: 144, Width: 16, Height: 16}}}
		out, _ := renderEnhanced(t, spec, input, -1, nil)
		if len(out) != len(input) {
			t.Fatalf("output count %d", len(out))
		}
		return decodePictures(t, out, chartW, chartH)
	}
	base, altered := render(nil), render(locations)
	const size = chartW * chartH * 3 / 2
	for i := range input {
		before, after := base[i*size:], altered[i*size:]
		checkPixel(t, after, chartW, 150, 8, 16)
		checkPixel(t, after, chartW, 164, 22, 88)
		checkPixel(t, after, chartW, 0, 12, int(before[12*chartW]))
		if after[28*chartW+22] < before[28*chartW+22]+15 || after[100*chartW+171] > before[100*chartW+171]-12 {
			t.Fatalf("frame %d: dark and highlight zones failed", i)
		}
		box := image.Rect(72, 40, 116, 84)
		if contrast(after, box) <= contrast(before, box) {
			t.Fatalf("detail zone %d failed", i)
		}
	}
}

func TestEnhancementEffectsAndNeutral(t *testing.T) {
	input := chart(t)
	render := func(e config.Enhancement) []byte {
		if e.Mode == "" {
			e.Mode = "manual"
		}
		if e.Strength == nil {
			e.Strength = new(100)
		}
		out, _ := renderEnhanced(t, config.Filter{ID: "quality", Enhancement: &e}, input, -1, nil)
		if len(out) != len(input) {
			t.Fatalf("output count %d", len(out))
		}
		return decodePictures(t, out, chartW, chartH)
	}
	base := render(config.Enhancement{})
	for _, e := range []config.Enhancement{{Mode: "analyze", Warmth: 20, Saturation: 50, Detail: 30}, {Strength: new(0), Warmth: 30, Detail: 16, Saturation: 50, Deblock: true}} {
		if !bytes.Equal(base, render(e)) {
			t.Fatal("neutral mode altered pixels")
		}
	}
	for _, e := range []config.Enhancement{{Denoise: 100}, {Detail: 100}, {Dehaze: 100}, {Warmth: 80}, {Saturation: -100}} {
		if bytes.Equal(base, render(e)) {
			t.Fatalf("effect missing: %+v", e)
		}
	}
	for name, e := range map[string]config.Enhancement{"stabilization": {Stabilize: true}, "deblock": {Deblock: true}, "combination": {Denoise: 40, Detail: 20, Deblock: true, Dehaze: 30, Stabilize: true}} {
		t.Run(name, func(t *testing.T) {
			input := sample(t, media.CodecH265, "320x192", 14, 2, 10)
			e.Mode = "manual"
			out, _ := renderEnhanced(t, config.Filter{ID: "quality", Enhancement: &e}, input, -1, nil)
			if len(out) != len(input) {
				t.Fatalf("%d frames", len(out))
			}
			pictures := decodePictures(t, out, 320, 192)
			const size = 320 * 192 * 3 / 2
			for i, u := range out {
				if u.PTS90k != int64(i)*9000 || i > 0 && bytes.Equal(pictures[(i-1)*size:i*size], pictures[i*size:(i+1)*size]) {
					t.Fatalf("frozen or mis-timed at %d", i)
				}
			}
		})
	}
}

func TestEnhancementVAAPI(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_VAAPI") != "1" {
		t.Skip("requires VAAPI H.264 hardware")
	}
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		spec := config.Filter{ID: "quality", Encoder: "h264_vaapi", VAAPIQP: 23, Enhancement: &config.Enhancement{Mode: "manual", Gamma: 1.32, AutoColor: true, Detail: 25, SampleSeconds: 1}, Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48}}}
		input := sample(t, codec, "384x256", 20, 2, 10)
		out, stats := renderEnhanced(t, spec, input, -1, nil)
		if len(out) != len(input) || stats.Samples != 2 {
			t.Fatalf("codec %v: %d frames, %d samples", codec, len(out), stats.Samples)
		}
		pictures := decodePictures(t, out, 384, 256)
		const size = 384 * 256 * 3 / 2
		for i, u := range out {
			if u.PTS90k != int64(i)*9000 || i > 0 && bytes.Equal(pictures[(i-1)*size:i*size], pictures[i*size:(i+1)*size]) {
				t.Fatalf("codec %v time or motion at %d", codec, i)
			}
			checkPixel(t, pictures[i*size:], 384, 20, 28, 16)
		}
	}
}

func TestEnhancementReferenceImageAndModelBoundaries(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	e := &config.Enhancement{Mode: "manual", ReferenceFile: "view.png"}
	spec := config.Filter{ID: "quality", Enhancement: e}
	if _, err := prepareAssets(t.Context(), spec, false); err == nil {
		t.Fatal("accepted missing reference")
	}
	img := image.NewGray(image.Rect(0, 0, 128, 72))
	for i := range img.Pix {
		img.Pix[i] = 112
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "view.png"), raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	_, stats := renderEnhanced(t, spec, chart(t), -1, nil)
	if stats.Reference == nil || stats.Reference.Mean != 112 {
		t.Fatalf("missing reference %+v", stats)
	}
	t.Setenv("STREAMBRIDGE_MODELS", dir)
	e.Model = "lowlight"
	if _, err := prepareAssets(t.Context(), spec, false); err == nil {
		t.Fatal("model missing")
	}
	if err := os.Symlink("view.png", filepath.Join(dir, "lowlight.model")); err == nil {
		if _, err := prepareAssets(t.Context(), spec, false); err == nil {
			t.Fatal("accepted model symlink")
		}
	}
	e.Model = "sr2x"
	if err := os.WriteFile(filepath.Join(dir, "sr2x.model"), raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAssets(t.Context(), spec, true); err == nil {
		t.Fatal("accepted invalid model")
	}
	if _, err := enhancementGraph(e, 1920, 1080, ""); err == nil {
		t.Fatal("model budget exceeded")
	}
}

func TestEnhancementH264HEVCReorderAndMask(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(fmt.Sprint(codec), func(t *testing.T) {
			spec := config.Filter{ID: "quality", Enhancement: &config.Enhancement{Mode: "analyze", AutoColor: true, SampleSeconds: 1}, Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 32}}}
			input := sample(t, codec, "192x128", 32, 2, 10)
			out, stats := renderEnhanced(t, spec, input, -1, nil)
			if stats.Samples != 4 || stats.Contrast < 50 || stats.Sharpness < 5 || stats.Coverage != 100 || len(out) != len(input) {
				t.Fatalf("output=%d stats=%+v", len(out), stats)
			}
			pixels := decodePictures(t, out, 192, 128)
			const size = 192 * 128 * 3 / 2
			for i, u := range out {
				if u.PTS90k != int64(i)*9000 || u.PTS90k != u.DTS90k {
					t.Fatalf("frame %d PTS %d DTS %d", i, u.PTS90k, u.DTS90k)
				}
				checkPixel(t, pixels[i*size:], 192, 20, 12, 16)
				if i > 0 && bytes.Equal(pixels[(i-1)*size:i*size], pixels[i*size:(i+1)*size]) {
					t.Fatalf("frozen at %d", i)
				}
			}
		})
	}
}

func TestEnhancementFrameLimitKeepsTimeAndMask(t *testing.T) {
	input := sample(t, media.CodecH264, "192x128", 32, 2, 10)
	for _, original := range []bool{false, true} {
		t.Run(fmt.Sprintf("original region=%t", original), func(t *testing.T) {
			settings := &config.Enhancement{Mode: "manual", Gamma: 1.4, Denoise: 30, Detail: 30, SampleSeconds: 1}
			if original {
				settings.Zones = []config.EnhancementZone{{Action: "original", Width: 25, Height: 50, Strength: 100}}
			}
			spec := config.Filter{ID: "quality", FPS: 5, Enhancement: settings,
				Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 32}}}
			out, stats := renderEnhanced(t, spec, input, -1, nil)
			if len(out) != len(input)/2 || stats.Samples != 4 {
				t.Fatalf("output=%d samples=%d", len(out), stats.Samples)
			}
			pictures := decodePictures(t, out, 192, 128)
			const size = 192 * 128 * 3 / 2
			for i, u := range out {
				if u.PTS90k != int64(i)*18000 || u.PTS90k != u.DTS90k {
					t.Fatalf("frame %d PTS %d DTS %d", i, u.PTS90k, u.DTS90k)
				}
				picture := pictures[i*size : (i+1)*size]
				checkPixel(t, picture, 192, 20, 12, 16)
				if i > 0 && bytes.Equal(picture, pictures[(i-1)*size:i*size]) {
					t.Fatalf("frozen at %d", i)
				}
			}
		})
	}
}

func TestEnhancementAdaptiveSelectRecovers(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(fmt.Sprint(codec), func(t *testing.T) {
			input := sample(t, codec, "192x128", 80, 2, 25)
			info, err := inspect(input[0], videoInfo{})
			if err != nil {
				t.Fatal(err)
			}
			spec := config.Filter{ID: "quality", Enhancement: &config.Enhancement{Mode: "manual", Gamma: 1.2, Denoise: 30, Detail: 30, SampleSeconds: 1},
				Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 32}}}
			chain, err := liveGraph(spec, info, "", 0, true)
			if err != nil {
				t.Fatal(err)
			}
			// Advance wall time at 60 ms per input picture for the first
			// second and at 20 ms thereafter. Media time always steps 40 ms.
			chain = strings.Replace(chain, "time(0)", "if(lt(t,1),1.5*t,1.5+0.5*(t-1))", 1)
			out, stats, _ := renderEnhancementGraph(t, spec, info, chain, input, -1, nil)
			if len(out) >= len(input) || len(out) < 40 || !out[0].Random || stats.Samples != 4 {
				t.Fatalf("output=%d samples=%d", len(out), stats.Samples)
			}
			pictures := decodePictures(t, out, 192, 128)
			const size = 192 * 128 * 3 / 2
			var maxGap int64
			for i, u := range out {
				picture := pictures[i*size : (i+1)*size]
				checkPixel(t, picture, 192, 20, 12, 16)
				if i == 0 {
					continue
				}
				gap := u.PTS90k - out[i-1].PTS90k
				maxGap = max(maxGap, gap)
				if gap <= 0 || gap > 14400 || gap%3600 != 0 || i > len(out)-20 && gap != 3600 {
					t.Fatalf("frame %d unexpected PTS gap %d", i, gap)
				}
				if bytes.Equal(picture, pictures[(i-1)*size:i*size]) {
					t.Fatalf("frozen at %d", i)
				}
			}
			t.Logf("%d/%d pictures, max PTS step %d ms, final 19 steps 40 ms", len(out), len(input), maxGap/90)
		})
	}
}

func TestEnhancementManualContinuous(t *testing.T) {
	spec := config.Filter{ID: "quality", Enhancement: &config.Enhancement{Mode: "manual", Gamma: 0.72, Strength: new(100)}, Layers: []config.FilterLayer{{Type: "mask", Width: 20, Height: 24}}}
	input := chart(t)
	next := &config.Enhancement{Mode: "manual", Gamma: 2.28, Strength: new(100)}
	out, stats := renderEnhanced(t, spec, input, 2, next)
	if len(out) != 4 || stats.Samples != 1 {
		t.Fatalf("output=%d stats=%+v", len(out), stats)
	}
	pixels := decodePictures(t, out, chartW, chartH)
	const size = chartW * chartH * 3 / 2
	for i, u := range out {
		if u.PTS90k != int64(i)*9000 {
			t.Fatalf("frame %d timestamp %d", i, u.PTS90k)
		}
		checkPixel(t, pixels[i*size:], chartW, 10, 10, 16)
		value := pixels[i*size+32*chartW+48]
		if i < 2 && value > 36 || i >= 2 && value < 92 {
			t.Fatalf("frame %d unexpected brightness %d", i, value)
		}
	}
}

func TestEnhancementSharedWorkerHotEditIdle(t *testing.T) {
	input := sample(t, media.CodecH264, "192x128", 12, 0, 10)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	source, target := media.NewFanout(64), media.NewFanout(64)
	first, _ := target.SubscribeUnits(ctx)
	defer first.Stop()
	second, _ := target.SubscribeUnits(ctx)
	defer second.Stop()
	var p Processing
	spec := config.Filter{ID: "enhance", Enhancement: &config.Enhancement{Mode: "auto", SampleSeconds: 1}}
	done := make(chan struct{})
	go func() { defer close(done); p.RunLimitedWithClock(ctx, spec, source, target, nil, nil) }()
	defer func() { stop(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for !source.Active() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !source.Active() {
		t.Fatal("worker missing")
	}
	start := time.Now()
	var frames []media.AccessUnit
	for i := range 34 {
		if i == 17 {
			p.SetEnhancement(&config.Enhancement{Mode: "manual", Gamma: 1.8, SampleSeconds: 1, Strength: new(100)})
		}
		u := input[i%10]
		u.PTS90k += int64(i/10) * 90000
		u.DTS90k = u.PTS90k
		u.Received = time.Now()
		if err := source.PublishUnit(u); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(start.Add(time.Duration(i+1) * 100 * time.Millisecond)))
		p.Snapshot()
	}
	for len(frames) < 32 {
		select {
		case a := <-first.C:
			b := <-second.C
			if a.Unit == nil || a.Unit != b.Unit {
				t.Fatal("target streams diverged")
			}
			frames = append(frames, *a.Unit)
		case <-ctx.Done():
			t.Fatalf("timeout: %d %+v", len(frames), p.Snapshot())
		}
	}
	stats := p.Snapshot()
	if stats.PID == 0 || stats.Starts != 1 || stats.Enhancement == nil || stats.Enhancement.Samples < 3 || stats.Enhancement.Gamma != 1.8 || stats.MaxGapMS > 800 {
		t.Fatalf("worker: %+v meter: %+v", stats, stats.Enhancement)
	}
	cpu := -1.0
	if stats.CPUPercent != nil {
		cpu = *stats.CPUPercent
	}
	t.Logf("worker frames=%d cpu=%.1f rss=%.1f latency=%d maxGap=%d samples=%d", len(frames), cpu, stats.RSSMiB, stats.LatencyMS, stats.MaxGapMS, stats.Enhancement.Samples)
	first.Stop()
	second.Stop()
	deadline = time.Now().Add(2 * time.Second)
	for p.Snapshot().State != "idle" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if status := p.Snapshot(); status.State != "idle" || status.PID != 0 || status.Enhancement != nil || source.Active() {
		t.Fatalf("idle: %+v", status)
	}
	pixels := decodePictures(t, frames, 192, 128)
	const size = 192 * 128 * 3 / 2
	var before, after int
	for i := range 192 * 128 {
		before += int(pixels[3*size+i])
		after += int(pixels[23*size+i])
	}
	if (after-before)/(192*128) < 12 {
		t.Fatalf("same scene did not brighten, delta %d", (after-before)/(192*128))
	}
}
