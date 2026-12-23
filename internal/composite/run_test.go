//go:build !lite && !liteweb

package composite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

func waitFor(t *testing.T, name string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", name)
		}
		time.Sleep(time.Millisecond)
	}
}

func run(t *testing.T, limiter *filter.Limiter, ids ...string) (*Source, map[string]*media.Fanout) {
	t.Helper()
	return runConfig(t, limiter, config.Composite{Sources: ids, Width: 320, Height: 96 * (len(ids) / 2)})
}

func runConfig(t *testing.T, limiter *filter.Limiter, spec config.Composite) (*Source, map[string]*media.Fanout) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := New("grid", media.NewFanout(64))
	inputs := make(map[string]*media.Fanout)
	for _, id := range spec.Sources {
		if _, exists := inputs[id]; !exists {
			inputs[id] = media.NewLimitedFanout(media.Limits{QueueSize: 64, MaxSessions: 1})
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx, spec, inputs, limiter)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("grid did not stop")
		}
	})
	return s, inputs
}

func TestGridAdmissionAndCancellation(t *testing.T) {
	l := filter.NewLimiter(1)
	_, release := l.Reserve()
	s, inputs := run(t, l, "left", "right")
	pending, ok := s.output.Reserve(t.Context())
	if !ok || l.Snapshot().Waiting != 0 || s.Snapshot().State != "idle" {
		t.Fatal("pending call started a grid")
	}
	pending.Start()
	waitFor(t, "queue admission", func() bool { return l.Snapshot().Waiting == 1 })
	if inputs["left"].Active() || inputs["right"].Active() {
		t.Fatal("queued grid started cameras")
	}
	pending.Stop()
	waitFor(t, "leave queue", func() bool { return l.Snapshot().Waiting == 0 })
	release()
	a, b := s.output.Subscribe(t.Context()), s.output.Subscribe(t.Context())
	waitFor(t, "camera subscriptions", func() bool { return inputs["left"].UnitsActive() && inputs["right"].UnitsActive() })
	a.Stop()
	if !inputs["left"].UnitsActive() || l.Snapshot().Active != 1 || inputs["left"].KeyframeEpoch() != 1 {
		t.Fatal("viewers did not share an upstream subscription and worker")
	}
	b.Stop()
	waitFor(t, "idle", func() bool { return !inputs["left"].Active() && !inputs["right"].Active() && l.Snapshot().Active == 0 })
}

func TestRepeatedCameraTileUsesOneSubscription(t *testing.T) {
	units := sample(t, media.CodecH264, "testsrc2=", 20)
	limiter := filter.NewLimiter(1)
	spec := config.Composite{
		Sources: []string{"camera", "camera"}, Width: 320, Height: 96, FPS: 10, BitrateKbps: 1500,
		TileTransforms: []config.CompositeTile{
			{CropWidthPercent: 50, CropHeightPercent: 100},
			{CropXPercent: 50, CropWidthPercent: 50, CropHeightPercent: 100, ScalePercent: 75, Rotation: 90, MirrorHorizontal: true},
		},
	}
	s, inputs := runConfig(t, limiter, spec)
	view, ok := s.output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("composite subscriber unavailable")
	}
	defer view.Stop()
	waitFor(t, "single camera subscription", func() bool { return inputs["camera"].UnitsActive() })
	start := time.Now()
	for i, unit := range units {
		time.Sleep(max(time.Until(start.Add(time.Duration(i)*10*time.Millisecond)), 0))
		unit.Received = time.Now()
		inputs["camera"].PublishUnit(unit)
	}
	waitFor(t, "repeated-tile output", func() bool { return s.Snapshot().VideoFrames >= 12 || s.Snapshot().Retries != 0 })
	if status := s.Snapshot(); status.State != "streaming" || status.VideoFrames < 12 || status.Retries != 0 || limiter.Snapshot().Active != 1 {
		t.Fatalf("repeated camera tile failed: %+v, limiter=%+v", status, limiter.Snapshot())
	}
	var stream bytes.Buffer
	for i := range 12 {
		select {
		case frame := <-view.C:
			stream.Write(frame.Unit.AnnexB())
			frame.Release()
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for output frame %d", i)
		}
	}
	pixels := ffmpeg(t, stream.Bytes(), "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	const width, height = 320, 96
	frameSize := width * height
	if len(pixels) != 12*frameSize {
		t.Fatalf("got %d decoded repeated-camera frames", len(pixels)/frameSize)
	}
	for i := range 12 {
		frame := pixels[i*frameSize : (i+1)*frameSize]
		var difference uint64
		for y := range height {
			for x := range width / 2 {
				left, right := frame[y*width+x], frame[y*width+width/2+x]
				difference += uint64(max(int(left)-int(right), int(right)-int(left)))
			}
		}
		if difference < 5*width/2*height {
			t.Fatalf("independently cropped, rotated and mirrored tiles look identical at frame %d", i)
		}
		if i > 0 && bytes.Equal(frame, pixels[(i-1)*frameSize:i*frameSize]) {
			t.Fatalf("repeated-camera output stopped changing at frame %d", i)
		}
	}
}

func TestRepeatedCameraTileGraphSharesDecodedTrack(t *testing.T) {
	cfg := config.Composite{
		Sources: []string{"camera", "camera"}, Width: 320, Height: 96, FPS: 10, BitrateKbps: 1500,
		TileTransforms: []config.CompositeTile{{CropWidthPercent: 50}, {
			CropXPercent: 50, CropWidthPercent: 50, ScalePercent: 75, Rotation: 90, MirrorHorizontal: true, Brightness: 0.2,
		}},
	}.WithDefaults()
	args := arguments(cfg)
	var graph string
	for i, arg := range args {
		if arg == "-filter_complex" && i+1 < len(args) {
			graph = args[i+1]
			break
		}
	}
	if graph == "" || !strings.Contains(graph, "[0:v:0]split=2[raw0][raw1]") || strings.Contains(graph, "[0:v:1]") {
		t.Fatalf("repeated source does not share a decoded track: %s", graph)
	}
	for _, filter := range []string{"[raw0]", "[raw1]", "crop=", "transpose=clock", "hflip", "eq=brightness=0.200000", "scale=120:72"} {
		if !strings.Contains(graph, filter) {
			t.Fatalf("tile filter %q missing from graph: %s", filter, graph)
		}
	}
}

func TestRepeatedCameraTileColorAdjustment(t *testing.T) {
	units := sample(t, media.CodecH264, "testsrc2=", 20)
	spec := config.Composite{
		Sources: []string{"camera", "camera"}, Width: 320, Height: 96, FPS: 10, BitrateKbps: 1500,
		TileTransforms: []config.CompositeTile{{}, {Brightness: 0.3}},
	}
	s, inputs := runConfig(t, filter.NewLimiter(1), spec)
	view, ok := s.output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("composite subscriber unavailable")
	}
	defer view.Stop()
	waitFor(t, "single color-filter source subscription", func() bool { return inputs["camera"].UnitsActive() })
	start := time.Now()
	for i, unit := range units {
		time.Sleep(max(time.Until(start.Add(time.Duration(i)*10*time.Millisecond)), 0))
		unit.Received = time.Now()
		inputs["camera"].PublishUnit(unit)
	}
	waitFor(t, "color-filtered composite frames", func() bool { return s.Snapshot().VideoFrames >= 8 || s.Snapshot().Retries != 0 })
	if status := s.Snapshot(); status.State != "streaming" || status.VideoFrames < 8 || status.Retries != 0 {
		t.Fatalf("per-tile color adjustment failed: %+v", status)
	}
	var stream bytes.Buffer
	for range 8 {
		select {
		case frame := <-view.C:
			stream.Write(frame.Unit.AnnexB())
			frame.Release()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for color-filtered frame")
		}
	}
	pixels := ffmpeg(t, stream.Bytes(), "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	const width, height = 320, 96
	frameSize := width * height
	if len(pixels) != 8*frameSize {
		t.Fatalf("got %d decoded color-adjusted frames", len(pixels)/frameSize)
	}
	for i := range 8 {
		frame := pixels[i*frameSize : (i+1)*frameSize]
		var left, right int
		for y := range height {
			for x := range width / 2 {
				left += int(frame[y*width+x])
				right += int(frame[y*width+width/2+x])
			}
		}
		if right-left < 15*width/2*height {
			t.Fatalf("brightness-adjusted tile not visibly brighter at frame %d: difference=%d", i, right-left)
		}
	}
}

func TestGridRejectsStalledOrMissingCamera(t *testing.T) {
	fresh := time.Now()
	stalled := fresh.Add(-liveTimeout - time.Second)
	transport := transport{cameras: []camera{{lastArrival: fresh}, {lastArrival: stalled}}}
	if err := transport.writeLive(picture{unit: media.AccessUnit{Received: fresh}}); !errors.Is(err, errStalled) {
		t.Fatalf("kept feeding an encoder with a stale tile: %v", err)
	}
	s := New("grid", media.NewFanout(4))
	view := s.output.Subscribe(t.Context())
	defer view.Stop()
	input := media.NewFanout(4)
	feeds := map[string]*media.Fanout{"first": input}
	err := s.compose(t.Context(), config.Composite{Sources: []string{"first", "missing"}}, feeds, nil)
	if err == nil || input.Active() || len(view.C) != 0 {
		t.Fatalf("missing camera left a live subscription or leaked a raw picture: %v", err)
	}
}

// Only synthetic local test patterns enter these pipes.
func ffmpeg(t *testing.T, data []byte, args ...string) []byte {
	t.Helper()
	t.Setenv("STREAMBRIDGE_FFMPEG", "")
	ff, err := filter.Executable()
	if err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ff, append([]string{"-loglevel", "error", "-threads", "1"}, args...)...)
	var diagnostic bytes.Buffer
	cmd.Env = filter.ChildEnv()
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	if err != nil {
		if strings.Contains(diagnostic.String(), "Unknown encoder") || strings.Contains(diagnostic.String(), "No such filter") {
			t.Skip(diagnostic.String())
		}
		t.Fatalf("FFmpeg: %v: %s", err, diagnostic.String())
	}
	return out
}

func sample(t *testing.T, codec media.Codec, pattern string, fps int) []media.AccessUnit {
	t.Helper()
	encoder, option, params := "libx264", "-x264-params", "repeat-headers=1:scenecut=0"
	if codec == media.CodecH265 {
		encoder, option, params = "libx265", "-x265-params", params+":pools=1:frame-threads=1:log-level=error"
	}
	data := ffmpeg(t, nil, "-f", "lavfi", "-i", fmt.Sprintf("%ssize=160x96:rate=%d", pattern, fps),
		"-frames:v", fmt.Sprint(fps*3), "-c:v", encoder, "-preset", "ultrafast", "-threads", "1", "-bf", "2", "-g", fmt.Sprint(fps),
		option, params, "-f", "mpegts", "pipe:1")
	r, err := mpegts.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var units []media.AccessUnit
	add := func(pts, dts int64, nalus [][]byte) error {
		random := h264.IsRandomAccess(nalus)
		if codec == media.CodecH265 {
			random = h265.IsRandomAccess(nalus)
		}
		units = append(units, media.AccessUnit{Codec: codec, PTS90k: pts, DTS90k: dts, NALUs: nalus, Random: random})
		return nil
	}
	if codec == media.CodecH265 {
		r.OnDataH265(r.Tracks()[0], add)
	} else {
		r.OnDataH264(r.Tracks()[0], add)
	}
	for r.Read() == nil {
	}
	if len(units) < 3*fps-1 || !units[0].Random {
		t.Fatalf("invalid %s sample with %d pictures", codec, len(units))
	}
	return units
}

func TestLiveMixedGrid(t *testing.T) {
	left := sample(t, media.CodecH264, "testsrc2=", 20)
	right := sample(t, media.CodecH265, "color=c=white:", 10)
	if err := Check(); err != nil {
		t.Fatal(err)
	}
	s, inputs := run(t, filter.NewLimiter(1), "left", "right")
	view, _ := s.output.SubscribeUnits(t.Context())
	ps := s.output.Subscribe(t.Context())
	waitFor(t, "both inputs", func() bool { return inputs["left"].Active() && inputs["right"].Active() })
	send := func(start time.Time, recovering bool) {
		for i := range 52 {
			time.Sleep(4 * time.Millisecond)
			at := start.Add(time.Duration(i) * 50 * time.Millisecond)
			a := left[i]
			a.Received = at
			a.DTS90k += 1 << 33
			a.PTS90k += 1 << 33
			inputs["left"].PublishUnit(a)
			if i%2 == 0 && (i >= 4 || recovering && i > 0) {
				index := (i - 4) / 2
				if recovering {
					// The IDR that reset the TS worker must be reused.
					index = i / 2
				}
				b := right[index]
				b.Received = at
				inputs["right"].PublishUnit(b)
				inputs["right"].PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{1}})
			}
		}
	}
	send(time.Now(), false)
	waitFor(t, "mixed grid output", func() bool { return s.Snapshot().VideoFrames >= 12 || s.Snapshot().Retries > 0 })
	st := s.Snapshot()
	if st.State != "streaming" || st.VideoFrames < 12 || st.Width != 320 || st.Height != 96 || st.Bytes == 0 || st.Retries != 0 {
		t.Fatalf("unexpected output: %+v", st)
	}
	var stream bytes.Buffer
	var last int64
	for i := range 12 {
		frame := <-view.C
		other := <-ps.C
		u := frame.Unit
		if u.Codec != media.CodecH264 || u.DTS90k != u.PTS90k || u.Discontinuity != (i == 0) || i == 0 && !u.Random || i > 0 && u.PTS90k-last != 9000 || other.Timestamp90k != uint32(u.PTS90k) || other.Discontinuity != u.Discontinuity || len(other.Payload) == 0 {
			t.Fatalf("invalid output %d, pts=%d, prior=%d", i, u.PTS90k, last)
		}
		last = u.PTS90k
		stream.Write(u.AnnexB())
		frame.Release()
		other.Release()
	}
	pixels := ffmpeg(t, stream.Bytes(), "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	const frameSize = 320 * 96
	if len(pixels) != 12*frameSize {
		t.Fatalf("got %d decoded frames", len(pixels)/frameSize)
	}
	for i := range 12 {
		frame := pixels[i*frameSize : (i+1)*frameSize]
		if frame[240+48*320] < 240 || frame[20+48*320] > 235 || i > 0 && bytes.Equal(frame, pixels[(i-1)*frameSize:i*frameSize]) {
			t.Fatalf("tile layout or motion failed at picture %d, left=%d right=%d", i, frame[20+48*320], frame[240+48*320])
		}
	}
	recovery := right[0]
	recovery.Discontinuity = true
	recovery.Received = time.Now()
	inputs["right"].PublishUnit(recovery)
	waitFor(t, "request new left keyframe", func() bool { return inputs["left"].KeyframeEpoch() > 1 })
	if len(view.C) != 0 || len(ps.C) != 0 || !inputs["right"].Active() || inputs["right"].KeyframeEpoch() != 1 {
		t.Fatal("grid retained stale pictures or reopened the recovered camera")
	}
	last, _ = s.output.LastPTS()
	send(recovery.Received, true)
	waitFor(t, "first recovery IDR", func() bool { return len(view.C) > 0 && len(ps.C) > 0 })
	frame, other := <-view.C, <-ps.C
	if !frame.Random || !frame.Discontinuity || frame.Unit.PTS90k <= last || !other.Random || !other.RecoveryRequired || other.Timestamp90k != uint32(frame.Unit.PTS90k) {
		t.Fatal("grid did not restart on a decodable IDR with increasing PTS")
	}
	frame.Release()
	other.Release()
	view.Stop()
	ps.Stop()
	waitFor(t, "worker release", func() bool {
		return s.Snapshot().State == "idle" && !inputs["left"].Active() && !inputs["right"].Active()
	})
}

func TestFourCamerasRealtime(t *testing.T) {
	units := sample(t, media.CodecH264, "testsrc2=", 20)
	limiter := filter.NewLimiter(1)
	s, inputs := run(t, limiter, "a", "b", "c", "d")
	view, _ := s.output.SubscribeUnits(t.Context())
	defer view.Stop()
	waitFor(t, "all cameras", func() bool { return inputs["d"].Active() })
	start := time.Now()
	var first, maxLatency time.Duration
	frames := 0
	var last int64
	for i, u := range units {
		time.Sleep(time.Until(start.Add(time.Duration(i) * 50 * time.Millisecond)))
		u.Received = time.Now()
		for _, input := range inputs {
			input.PublishUnit(u)
		}
		for len(view.C) > 0 {
			f := <-view.C
			if frames == 0 {
				first = time.Since(start)
			} else if f.Discontinuity || f.Unit.PTS90k-last != 9000 {
				t.Fatalf("discontinuity at frame %d: %d -> %d", frames, last, f.Unit.PTS90k)
			}
			last = f.Unit.PTS90k
			maxLatency = max(maxLatency, time.Since(f.Unit.Received))
			frames++
			f.Release()
		}
	}
	stats := s.Snapshot()
	t.Logf("4 x 160x96 20fps AVC B-frames -> 320x192 10fps, %d live frames, first %v, max gap %dms, max observed latency %v", frames, first, stats.MaxInputGapMS, maxLatency)
	if frames < 22 || stats.Retries != 0 || stats.Height != 192 || limiter.Snapshot().Active != 1 {
		t.Fatalf("four-camera continuity failure: %+v", stats)
	}
}
