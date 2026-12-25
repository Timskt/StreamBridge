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

func runConfig(t *testing.T, limiter *filter.Limiter, spec config.Composite, initialAudio ...media.Codec) (*Source, map[string]*media.Fanout) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := New("grid", media.NewFanout(64))
	inputs := make(map[string]*media.Fanout)
	for _, id := range spec.Sources {
		if _, exists := inputs[id]; !exists {
			inputs[id] = media.NewLimitedFanout(media.Limits{QueueSize: 64, MaxSessions: 1})
		}
	}
	if spec.AudioSource != "" && len(initialAudio) > 0 {
		inputs[spec.AudioSource].SetAudioFormat(initialAudio[0], 8000, 1)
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
	spec := config.Composite{Sources: []string{"left", "right"}, AudioSource: "right", Width: 320, Height: 96}
	s, inputs := runConfig(t, filter.NewLimiter(1), spec, media.CodecG711A)
	view, _ := s.output.SubscribeUnits(t.Context())
	ps := s.output.Subscribe(t.Context())
	waitFor(t, "both inputs", func() bool { return inputs["left"].Active() && inputs["right"].Active() })
	send := func(start time.Time, recovering bool) {
		for i := range 52 {
			at := start.Add(time.Duration(i) * 50 * time.Millisecond)
			// Keep the synthetic feed close to its 20 fps media clock. Sending
			// 2.5 seconds of interleaved video/audio in 200 ms made the test
			// depend on host scheduling and exercised queue shedding instead of
			// steady-state audio passthrough.
			time.Sleep(max(time.Until(at), 0))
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
				audioPTS := at.Sub(start).Milliseconds() * 90
				audio := media.AccessUnit{Codec: media.CodecG711A, Payload: bytes.Repeat([]byte{0xd5}, 160), PTS90k: audioPTS, DTS90k: audioPTS, Received: at}
				inputs["right"].PublishUnit(audio)
			}
		}
	}
	send(time.Now(), false)
	waitFor(t, "mixed grid output", func() bool { return s.Snapshot().VideoFrames >= 12 || s.Snapshot().Retries > 0 })
	st := s.Snapshot()
	if st.State != "streaming" || st.VideoFrames < 12 || st.Width != 320 || st.Height != 96 || st.Bytes == 0 || st.Retries != 0 {
		t.Fatalf("unexpected output: %+v", st)
	}
	if codec, rate, channels := s.output.AudioFormat(); codec != media.CodecG711A || rate != 8000 || channels != 1 {
		t.Fatalf("selected G.711 output format was not preserved: %s %d Hz %d ch", codec, rate, channels)
	}
	var stream bytes.Buffer
	var videoPTS, audioPTS, audioPSPTS []int64
	var audioUnits, audioPSFrames int
	last := int64(0)
	deadline := time.After(3 * time.Second)
	for len(videoPTS) < 20 || audioUnits < 5 || audioPSFrames < 5 {
		select {
		case frame := <-view.C:
			u := frame.Unit
			if u.IsAudio() {
				if u.Codec != media.CodecG711A || len(u.Payload) != 160 || !bytes.Equal(u.Payload[:4], []byte{0xd5, 0xd5, 0xd5, 0xd5}) {
					t.Fatalf("selected audio payload was changed: codec=%s bytes=%d", u.Codec, len(u.Payload))
				}
				audioPTS = append(audioPTS, u.PTS90k)
				audioUnits++
			} else {
				i := len(videoPTS)
				if u.Codec != media.CodecH264 || u.DTS90k != u.PTS90k || u.Discontinuity != (i == 0) || i == 0 && !u.Random || i > 0 && u.PTS90k-last != 9000 {
					t.Fatalf("invalid output video %d, pts=%d, prior=%d", i, u.PTS90k, last)
				}
				last = u.PTS90k
				videoPTS = append(videoPTS, u.PTS90k)
				stream.Write(u.AnnexB())
			}
			frame.Release()
		case frame := <-ps.C:
			if frame.Codec == media.CodecG711A {
				if len(frame.Payload) == 0 {
					t.Fatal("G.711 PS frame is empty")
				}
				audioPSFrames++
				audioPSPTS = append(audioPSPTS, int64(frame.Timestamp90k))
			} else if frame.Codec == media.CodecH264 {
			} else {
				t.Fatalf("unexpected composite PS codec %q", frame.Codec)
			}
			frame.Release()
		case <-deadline:
			t.Fatalf("composite audio fanout stalled: video=%d units=%d ps=%d", len(videoPTS), audioUnits, audioPSFrames)
		}
	}
	for index, pts := range audioPTS {
		nearest := int64(^uint64(0) >> 1)
		for _, video := range videoPTS {
			delta := pts - video
			if delta < 0 {
				delta = -delta
			}
			nearest = min(nearest, delta)
		}
		if nearest > 45000 {
			t.Fatalf("composite G.711 PTS drifted %d ticks from video: audio=%v video=%v", nearest, audioPTS, videoPTS)
		}
		if index > 0 && pts <= audioPTS[index-1] {
			t.Fatalf("selected G.711 PTS did not advance: %v", audioPTS)
		}
	}
	for i := range min(len(audioPTS), len(audioPSPTS)) {
		if uint32(audioPTS[i]) != uint32(audioPSPTS[i]) {
			t.Fatalf("G.711 PS timestamp %d does not match selected audio unit %d", audioPSPTS[i], audioPTS[i])
		}
	}
	pixels := ffmpeg(t, stream.Bytes(), "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	const frameSize = 320 * 96
	if len(pixels) != len(videoPTS)*frameSize {
		t.Fatalf("got %d decoded frames", len(pixels)/frameSize)
	}
	for i := range len(videoPTS) {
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
	audioRecovered := false
	audioDeadline := time.After(2 * time.Second)
	for !audioRecovered {
		select {
		case unit := <-view.C:
			if unit.Unit.IsAudio() {
				if unit.Unit.Codec != media.CodecG711A {
					t.Fatalf("reconnected grid selected unexpected audio codec %s", unit.Unit.Codec)
				}
				audioRecovered = true
			}
			unit.Release()
		case <-audioDeadline:
			t.Fatal("selected G.711 audio did not resume after a video discontinuity")
		}
	}
	view.Stop()
	ps.Stop()
	waitFor(t, "worker release", func() bool {
		return s.Snapshot().State == "idle" && !inputs["left"].Active() && !inputs["right"].Active()
	})
}

func TestCompositeAudioDefaultsToMute(t *testing.T) {
	units := sample(t, media.CodecH264, "testsrc2=", 20)
	spec := config.Composite{Sources: []string{"camera", "camera"}, Width: 320, Height: 96, FPS: 10, BitrateKbps: 1500}
	s, inputs := runConfig(t, filter.NewLimiter(1), spec, media.CodecG711A)
	view, ok := s.output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("composite subscriber unavailable")
	}
	defer view.Stop()
	waitFor(t, "muted source subscription", func() bool { return inputs["camera"].UnitsActive() })
	start := time.Now()
	for i, unit := range units {
		at := start.Add(time.Duration(i) * 50 * time.Millisecond)
		time.Sleep(max(time.Until(at), 0))
		unit.Received = at
		inputs["camera"].PublishUnit(unit)
		inputs["camera"].PublishUnit(media.AccessUnit{
			Codec: media.CodecG711A, Payload: bytes.Repeat([]byte{0xd5}, 160),
			PTS90k: unit.PTS90k, DTS90k: unit.PTS90k, Received: at,
		})
	}
	waitFor(t, "muted composite video", func() bool { return s.Snapshot().VideoFrames >= 8 || s.Snapshot().Retries > 0 })
	if codec := s.output.AudioCodec(); codec != "" {
		t.Fatalf("default composite output should be muted, got %s", codec)
	}
	frames := 0
	deadline := time.After(2 * time.Second)
	for frames < 8 {
		select {
		case frame := <-view.C:
			if frame.Unit.IsAudio() {
				t.Fatalf("default-muted composite forwarded %s", frame.Unit.Codec)
			}
			frames++
			frame.Release()
		case <-deadline:
			t.Fatalf("muted composite video stalled after %d frames", frames)
		}
	}
}

func TestCompositeAudioCopiesInputPayloadAndDropsOutOfOrderAudio(t *testing.T) {
	output := media.NewFanout(8)
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("composite output subscription unavailable")
	}
	defer sub.Stop()
	mux, err := media.NewProgramMuxer(media.CodecH264, media.CodecG711A)
	if err != nil {
		t.Fatal(err)
	}
	clock := outputClock{
		joined: time.Now(), mux: mux, source: &Source{output: output}, audioCodec: media.CodecG711A,
		audioBasePTS: 0, audioBaseSet: true, started: true,
	}
	payload := bytes.Repeat([]byte{0xd5}, 160)
	unit := media.AccessUnit{Codec: media.CodecG711A, Payload: payload, PTS90k: 9000, DTS90k: 9000, Received: time.Now()}
	if err := clock.publishAudio(unit); err != nil {
		t.Fatal(err)
	}
	clear(payload)
	frame := <-sub.C
	if frame.Unit.Codec != media.CodecG711A || frame.Unit.PTS90k != 9000 || !bytes.Equal(frame.Unit.Payload, bytes.Repeat([]byte{0xd5}, 160)) {
		t.Fatal("composite audio did not retain an owned G.711 payload and its timestamp")
	}
	frame.Release()

	if err := clock.publishAudio(media.AccessUnit{
		Codec: media.CodecG711A, Payload: bytes.Repeat([]byte{0x55}, 160), PTS90k: 4500, DTS90k: 4500, Received: time.Now(),
	}); err != nil {
		t.Fatalf("out-of-order audio stopped video: %v", err)
	}
	if len(sub.C) != 0 {
		t.Fatal("out-of-order audio was forwarded")
	}
}

func TestCompositeAudioTimestampUsesJoinedCaptureTimeline(t *testing.T) {
	joined := time.Now()
	output := media.NewFanout(8)
	output.SetAudioFormat(media.CodecG711U, 8000, 1)
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("composite output subscription unavailable")
	}
	defer sub.Stop()
	video := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 90000, DTS90k: 90000, Received: joined.Add(time.Second)}
	output.PublishUnit(video)
	mux, err := media.NewProgramMuxer(media.CodecH264, media.CodecG711U)
	if err != nil {
		t.Fatal(err)
	}
	clock := outputClock{joined: joined, mux: mux, source: &Source{output: output}, audioCodec: media.CodecG711U, started: true}
	unit := media.AccessUnit{
		Codec: media.CodecG711U, Payload: bytes.Repeat([]byte{0x7f}, 160),
		PTS90k: 90000, DTS90k: 90000, Received: joined.Add(time.Second),
	}
	if err := clock.publishAudio(unit); err != nil {
		t.Fatal(err)
	}
	videoFrame, audioFrame := <-sub.C, <-sub.C
	defer videoFrame.Release()
	defer audioFrame.Release()
	if videoFrame.Unit.Codec != media.CodecH264 || audioFrame.Unit.Codec != media.CodecG711U ||
		videoFrame.Unit.PTS90k != 90000 || audioFrame.Unit.PTS90k != 90000 || audioFrame.Unit.DTS90k != 90000 {
		t.Fatalf("audio did not retain 90-kHz capture synchronization: video=%+v audio=%+v", *videoFrame.Unit, *audioFrame.Unit)
	}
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
