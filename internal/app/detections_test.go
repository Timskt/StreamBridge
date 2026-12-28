//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

// Construct the normal source and rendition workers without a network pull.
func detectionGateway(t *testing.T, specs ...config.Filter) (*Gateway, *input) {
	t.Helper()
	in, err := prepareInput(t.Context(), config.Source{ID: "cam", QueueSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{inputs: map[string]*input{"cam": in}, filterLimiter: filter.NewLimiter(1)}
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		in.cancel()
		for _, v := range in.variants {
			v.close()
		}
	})
	for _, spec := range specs {
		v := newVariant(in)
		in.variants[spec.ID] = v
		v.apply(spec, in.source.Fanout, g.filterLimiter)
	}
	return g, in
}

func TestDetectionSizeAfterResize(t *testing.T) {
	spec := config.Filter{Layers: []config.FilterLayer{
		{Type: "resize", Width: 1280, Height: 720},
		{Type: "rotate", Angle: 90},
		{Type: "resize", Width: 320, Height: 640, Disabled: true},
	}}
	if w, h := detectionSize(spec, 3840, 2160); w != 720 || h != 1280 {
		t.Fatalf("wrong detection coordinates: %dx%d", w, h)
	}
}

func TestDetectionsPreserveMasksAndSceneOrder(t *testing.T) {
	base := []config.FilterLayer{
		{Type: "mask", Width: 24, Height: 24},
		{Type: "crop", Width: 120, Height: 80},
		{Type: "rotate", Angle: 90},
		{Type: "rotate", Angle: 90, Disabled: true},
		{Type: "mask", X: 40, Width: 32, Height: 16},
	}
	sceneMask := base[4]
	spec := config.Filter{ID: "masked", Width: 40, Height: 60, Mute: true, Layers: base[:4], Scenes: []config.FilterScene{{
		Schedule: config.Schedule{TimeZone: "UTC", Start: "01:00", End: "02:00", Days: []string{"mon"}},
		Layers:   []config.FilterLayer{sceneMask},
	}}}
	if w, h := detectionSize(spec, 640, 360); w != 80 || h != 120 {
		t.Fatalf("wrong detection coordinates: %dx%d", w, h)
	}
	updated := withDetections(spec, []DetectionBox{{X: 10, Y: 10, Width: 60, Height: 100}})
	if base[4] != sceneMask || len(spec.Layers) != 4 {
		t.Fatal("temporary box overwrote the configured layer storage")
	}
	plan, err := config.CompileFilter(updated)
	if err != nil {
		t.Fatal(err)
	}
	active := plan.At(time.Date(2026, 1, 5, 1, 30, 0, 0, time.UTC))
	if len(active.Layers) != 6 || !slices.Equal(active.Layers[:4], spec.Layers) || active.Layers[4].Type != "box" || active.Layers[5] != sceneMask || !active.Mute || active.Width != 40 {
		t.Fatalf("template or layer order changed: %+v", active)
	}
}

func TestDetectionsRenewExpireAndRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := config.Filter{ID: "masked", Layers: []config.FilterLayer{{Type: "crop", Width: 120, Height: 80}, {Type: "mask", Width: 24, Height: 24}}}
		g, in := detectionGateway(t, spec, config.Filter{ID: "other"})
		v := in.variants[spec.ID]
		other := in.variants["other"].done
		output := v.output
		sub, ok := output.SubscribeUnits(t.Context())
		if !ok {
			t.Fatal("missing subscription")
		}
		defer sub.Stop()
		synctest.Wait()
		initial := in.source.Fanout.KeyframeEpoch()
		boxes := []DetectionBox{{X: 20, Y: 10, Width: 100, Height: 70}}
		update := func(ttl int, boxes []DetectionBox, want error) {
			t.Helper()
			if err := g.UpdateDetections("cam", spec.ID, ttl, boxes); !errors.Is(err, want) {
				t.Fatalf("update: got %v, want %v", err, want)
			}
			synctest.Wait()
		}
		update(1, boxes, nil)
		photo, valid, ok := g.DetectionFrames("cam", spec.ID, boxes)
		if !ok || !valid() {
			t.Fatal("new detection was unavailable for capture")
		}
		defer photo.Stop()
		if in.source.Fanout.KeyframeEpoch() != initial+1 || !reflect.DeepEqual(v.spec, spec) {
			t.Fatal("expected one restart against the intact template")
		}
		boxes[0].X--
		update(1, boxes, ErrDetectionRate)
		update(1, []DetectionBox{}, ErrDetectionRate)
		boxes[0].X++
		time.Sleep(500 * time.Millisecond)
		update(1, boxes, nil)
		g.mu.Lock()
		v.apply(spec, in.source.Fanout, g.filterLimiter)
		g.mu.Unlock()
		time.Sleep(600 * time.Millisecond)
		synctest.Wait()
		if in.source.Fanout.KeyframeEpoch() != initial+1 || !valid() {
			t.Fatal("renewal or unrelated reload restarted the encoder, or stale expiry fired")
		}
		time.Sleep(400 * time.Millisecond)
		synctest.Wait()
		if len(v.detections.boxes) > 0 || in.source.Fanout.KeyframeEpoch() != initial+2 || valid() {
			t.Fatal("renewed detection failed to expire exactly once")
		}
		update(1, boxes, ErrDetectionRate)
		time.Sleep(time.Second)
		update(60, boxes, nil)
		time.Sleep(time.Second)
		update(1, []DetectionBox{}, nil)
		worker := v.done
		update(1, []DetectionBox{}, nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		if v.done != worker || v.output != output || !output.Active() || in.variants["other"].done != other || g.filterLimiter.Snapshot().Active != 1 {
			t.Fatal("clear disturbed another rendition, subscription, or worker limit")
		}
	})
}

func TestDetectionsReloadAndCloseCancelExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := config.Filter{ID: "masked", Layers: []config.FilterLayer{{Type: "crop", Width: 120, Height: 80}}}
		g, in := detectionGateway(t, spec)
		v := in.variants[spec.ID]
		update := func() error {
			return g.UpdateDetections("cam", spec.ID, 1, []DetectionBox{{Width: 64, Height: 32}})
		}
		if err := update(); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		spec.Layers = append(spec.Layers, config.FilterLayer{Type: "mask", Width: 96, Height: 64})
		v.apply(spec, in.source.Fanout, g.filterLimiter)
		g.mu.Unlock()
		worker := v.done
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if v.detections != nil || v.done != worker || !reflect.DeepEqual(v.spec, spec) || in.source.Fanout.Active() {
			t.Fatal("expired boxes restored an old template or activated an idle stream")
		}
		if err := update(); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		v.close()
		g.mu.Unlock()
		worker = v.done
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if v.done != worker || v.detections != nil || update() == nil {
			t.Fatal("retired variant accepted or restarted a worker")
		}
	})
}

func TestDetectionsRejectInvalidOrUnavailableInputs(t *testing.T) {
	spec := config.Filter{ID: "masked", Layers: []config.FilterLayer{{Type: "crop", Width: 120, Height: 80}}}
	g, in := detectionGateway(t, spec, config.Filter{ID: "unknown-size"})
	v := in.variants[spec.ID]
	worker := v.done
	valid := []DetectionBox{{Width: 10, Height: 20}}
	for _, invalid := range []struct {
		ttl   int
		boxes []DetectionBox
	}{
		{0, valid}, {61, valid}, {1, nil}, {1, slices.Repeat(valid, 9)},
		{1, []DetectionBox{{X: -1, Width: 20, Height: 20}}},
		{1, []DetectionBox{{X: math.MaxInt, Width: 20, Height: 20}}},
		{1, []DetectionBox{{Width: 10, Height: math.MaxInt}}},
		{1, []DetectionBox{{Width: 1, Height: 10}}},
		{1, []DetectionBox{{Y: 21, Width: 10, Height: 60}}},
	} {
		if err := g.UpdateDetections("cam", spec.ID, invalid.ttl, invalid.boxes); !errors.Is(err, ErrInvalidDetections) {
			t.Fatalf("invalid input %+v: %v", invalid, err)
		}
	}
	for _, id := range []string{"other", "unknown-size"} {
		if err := g.UpdateDetections("cam", id, 1, valid); !errors.Is(err, errDetectionUnavailable) {
			t.Fatalf("unavailable variant %q: %v", id, err)
		}
	}
	if v.done != worker || v.detections != nil || len(in.variants) != 2 || in.source.Fanout.Active() {
		t.Fatal("invalid request changed a worker or created a rendition")
	}
	spec.Layers = slices.Repeat(spec.Layers, 32)
	v.apply(spec, in.source.Fanout, g.filterLimiter)
	if err := g.UpdateDetections("cam", spec.ID, 1, valid); !errors.Is(err, ErrInvalidDetections) {
		t.Fatal("exceeded the combined layer budget", err)
	}
}

// Decode a real frame on the same subscription before, during and after a
// detection. All three must retain the black mask over the white input.
func TestDetectionsLivePixels(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, ff, "-v", "error", "-f", "lavfi", "-i", "color=c=white:s=160x96:r=20", "-frames:v", "1", "-threads", "1", "-c:v", "libx264", "-g", "1", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skip("FFmpeg lavfi and libx264 required")
	}
	var nalus h264.AnnexB
	if err := nalus.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	spec := config.Filter{ID: "private", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 96}, {Type: "mask", Width: 32, Height: 32}}}
	g, in := detectionGateway(t, spec)
	sub, ok := g.Units("cam/private")
	if !ok {
		t.Fatal("missing filtered subscription")
	}
	defer sub.Stop()
	input := in.source.Fanout
	var encoded bytes.Buffer
	for stage := 1; stage <= 3; stage++ {
		if stage == 2 {
			boxes := []DetectionBox{{X: 48, Y: 16, Width: 64, Height: 56}}
			if err := g.UpdateDetections("cam", spec.ID, 2, boxes); err != nil {
				t.Fatal(err)
			}
		}
		if stage == 3 {
			// Feedback can advance KeyframeEpoch without changing the encoder.
			// Wait for expiry to retire the annotated worker before feeding the
			// next sequence, even when feedback arrives during the TTL.
			g.mu.Lock()
			annotated := in.variants[spec.ID].done
			g.mu.Unlock()
			input.RequestKeyframe()
			select {
			case <-annotated:
			case <-ctx.Done():
				t.Fatal("detection expiry did not stop the annotated worker")
			}
		}
		for !input.UnitsActive() {
			select {
			case <-input.Changes():
			case <-ctx.Done():
				t.Fatalf("stage %d did not subscribe", stage)
			}
		}
		for i := range 16 {
			pts := int64(stage)*180000 + int64(i)*4500
			if err := input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: nalus, Random: true, PTS90k: pts, DTS90k: pts, Received: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case frame, open := <-sub.C:
			if !open || !frame.Random || !frame.Discontinuity || frame.Unit.PTS90k != int64(stage)*180000 {
				t.Fatalf("stage %d missing fresh keyframe", stage)
			}
			encoded.Write(frame.Unit.AnnexB())
			frame.Release()
		case <-ctx.Done():
			t.Fatalf("stage %d had no encoded video", stage)
		}
	}
	decode := exec.CommandContext(ctx, ff, "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-threads", "1", "-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
	decode.Stdin = &encoded
	pixels, err := decode.Output()
	const frameSize = 160 * 96 * 3
	if err != nil || len(pixels) != 3*frameSize {
		t.Fatalf("decode: %v, bytes=%d", err, len(pixels))
	}
	for stage := range 3 {
		pixel := func(x, y int) []byte {
			start := stage*frameSize + (y*160+x)*3
			return pixels[start : start+3]
		}
		mask, center, edge := pixel(16, 16), pixel(80, 40), pixel(49, 40)
		if slices.Max(mask) > 40 || slices.Min(center) < 210 {
			t.Fatalf("stage %d invalid mask=%v or center=%v", stage+1, mask, center)
		}
		if stage == 1 && (edge[0] < 175 || edge[1] > 80 || edge[2] > 80) || stage != 1 && slices.Min(edge) < 210 {
			t.Fatalf("stage %d invalid edge=%v", stage+1, edge)
		}
	}
}

func TestReloadHotSwitchesPrivacyMaskForActivePlayback(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, ff, "-v", "error", "-f", "lavfi", "-i", "color=c=white:s=160x96:r=20", "-frames:v", "1", "-threads", "1", "-c:v", "libx264", "-g", "1", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skip("FFmpeg lavfi and libx264 required")
	}
	var nalus h264.AnnexB
	if err := nalus.Unmarshal(data); err != nil {
		t.Fatal(err)
	}

	raw := fmt.Sprintf("rtsp_listen: \"127.0.0.1:%d\"\n", freePort(t)) + strings.Join([]string{
		"log_level: error",
		"sources:",
		"  - id: cam",
		"    url: rtsp://127.0.0.1:1/live",
		"    on_demand: true",
		"    rtsp_outputs: [{path: /cam, filter: private, username: local, password: local}]",
		"filters:",
		"  - id: private",
		"    layers:",
		"      - type: crop",
		"        width: 160",
		"        height: 96",
		"    director_scenes:",
		"      - id: privacy-scene",
		"        audio: mute",
		"        priority: 80",
		"        layers:",
		"          - type: mask",
		"            x: 48",
		"            y: 32",
		"            width: 32",
		"            height: 32",
		"",
	}, "\n")
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	gctx, stopGateway := context.WithCancel(ctx)
	g := &Gateway{ctx: gctx, level: new(slog.LevelVar)}
	if err := g.configure(cfg); err != nil {
		stopGateway()
		t.Fatal(err)
	}
	managerDone := make(chan error, 1)
	go func() { managerDone <- g.runManager(stopGateway) }()
	select {
	case <-g.manager.Started():
	case <-ctx.Done():
		t.Fatal("local manager did not start")
	}
	t.Cleanup(func() {
		stopGateway()
		select {
		case err := <-managerDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("gateway cleanup timed out")
		}
	})

	sub, ok := g.Units("cam/private")
	if !ok {
		t.Fatal("filtered playback subscription failed")
	}
	defer sub.Stop()
	in := g.inputs["cam"]
	v := in.variants["private"]
	output, firstWorker := v.output, v.done
	awaitInput := func(previousEpoch uint64) {
		t.Helper()
		for !in.source.Fanout.UnitsActive() || in.source.Fanout.KeyframeEpoch() <= previousEpoch {
			select {
			case <-in.source.Fanout.Changes():
			case <-ctx.Done():
				t.Fatal("filter did not subscribe to the source")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	publishWhiteFrames := func(stage int) {
		t.Helper()
		for frame := range 16 {
			pts := int64(stage*180000 + frame*4500)
			in.source.Fanout.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: nalus, Random: true, PTS90k: pts, DTS90k: pts, Received: time.Now()})
		}
	}
	capture := func(stage int) media.PSFrame {
		t.Helper()
		select {
		case frame, open := <-sub.C:
			if !open || frame.Unit == nil || !frame.Random {
				t.Fatalf("stage %d has no encoded random-access frame", stage)
			}
			return frame
		case <-ctx.Done():
			t.Fatalf("stage %d had no encoded playback frame", stage)
			return media.PSFrame{}
		}
	}
	decode := func(frame media.PSFrame) []byte {
		t.Helper()
		command := exec.CommandContext(ctx, ff, "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-threads", "1", "-frames:v", "1", "-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
		command.Stdin = bytes.NewReader(frame.Unit.AnnexB())
		pixels, decodeErr := command.Output()
		frame.Release()
		if decodeErr != nil || len(pixels) != 160*96*3 {
			t.Fatalf("decode stage frame: %v, bytes=%d", decodeErr, len(pixels))
		}
		return pixels
	}
	pixel := func(pixels []byte, x, y int) []byte {
		start := (y*160 + x) * 3
		return pixels[start : start+3]
	}

	awaitInput(0)
	publishWhiteFrames(1)
	initial := decode(capture(1))
	if slices.Min(pixel(initial, 16, 16)) < 210 {
		t.Fatal("baseline playback was unexpectedly dark before the mask was configured")
	}
	if !output.Active() {
		t.Fatal("initial playback subscription is not active")
	}

	previousEpoch := in.source.Fanout.KeyframeEpoch()
	updated := strings.Replace(raw, "    director_scenes:\n", strings.Join([]string{
		"      - type: mask",
		"        x: 0",
		"        y: 0",
		"        width: 32",
		"        height: 32",
		"    director_scenes:",
	}, "\n")+"\n", 1)
	if err := g.Reload([]byte(updated)); err != nil {
		t.Fatal(err)
	}
	if v.output != output || !output.Active() {
		t.Fatal("filter reload replaced or disconnected the active playback fanout")
	}
	select {
	case <-firstWorker:
	default:
		t.Fatal("old encoder worker remained active after the filter reload")
	}
	if v.done == firstWorker {
		t.Fatal("filter reload did not install a new encoder worker")
	}
	awaitInput(previousEpoch)
	publishWhiteFrames(2)
	masked := decode(capture(2))
	if slices.Max(pixel(masked, 16, 16)) > 40 || slices.Min(pixel(masked, 80, 40)) < 210 {
		t.Fatalf("reloaded playback did not apply the privacy mask: masked=%v center=%v", pixel(masked, 16, 16), pixel(masked, 80, 40))
	}
	if !output.Active() {
		t.Fatal("active playback subscription stopped during filter reload")
	}

	previousEpoch = in.source.Fanout.KeyframeEpoch()
	status, err := g.DirectScene(DirectorCommand{
		Source: "cam", Filter: "private", Action: "trigger", ID: "privacy", Scene: "privacy-scene",
		Mode: string(automation.DirectorSet),
	})
	if err != nil || !status.Configured || status.Scene != "privacy-scene" || status.State != "waiting_keyframe" {
		t.Fatalf("live director scene did not enter its keyframe transition: %+v, %v", status, err)
	}
	if v.output != output || !output.Active() {
		t.Fatal("director scene replaced or disconnected the live output fanout")
	}
	awaitInput(previousEpoch)
	publishWhiteFrames(3)
	directorMasked := decode(capture(3))
	if slices.Max(pixel(directorMasked, 16, 16)) > 40 || slices.Max(pixel(directorMasked, 56, 40)) > 40 || slices.Min(pixel(directorMasked, 120, 60)) < 210 {
		t.Fatalf("director layer failed to preserve the baseline privacy mask or apply its scene mask: baseline=%v scene=%v clear=%v", pixel(directorMasked, 16, 16), pixel(directorMasked, 56, 40), pixel(directorMasked, 120, 60))
	}

	previousEpoch = in.source.Fanout.KeyframeEpoch()
	status, err = g.DirectScene(DirectorCommand{Source: "cam", Filter: "private", Action: "cancel", ID: "privacy"})
	if err != nil || status.Scene != "" || status.State != "waiting_keyframe" {
		t.Fatalf("director cancellation did not restore the baseline: %+v, %v", status, err)
	}
	awaitInput(previousEpoch)
	publishWhiteFrames(4)
	restored := decode(capture(4))
	if slices.Max(pixel(restored, 16, 16)) > 40 || slices.Min(pixel(restored, 56, 40)) < 210 {
		t.Fatalf("scene cancellation lost the baseline privacy mask or retained its temporary layer: baseline=%v temporary=%v", pixel(restored, 16, 16), pixel(restored, 56, 40))
	}
	if v.output != output || !output.Active() {
		t.Fatal("scene activation or cancellation disturbed active playback")
	}
}
