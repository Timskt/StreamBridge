//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"

	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

func TestVideoLoopSharesOneEncoderAndProgramStream(t *testing.T) {
	checkVideoLoop(t, "h264")
}

func TestHEVCVideoLoopSharesOneEncoderAndProgramStream(t *testing.T) {
	checkVideoLoop(t, "h265")
}

func checkVideoLoop(t *testing.T, codec string) {
	ff, dir, scratch := liveTestEnvironment(t, true)
	if codec == "h265" {
		if err := CheckHEVC(); err != nil {
			t.Skip(err)
		}
	}
	const width, height, fps = 160, 96, 10
	file := "short-audio.mp4"
	liveCommand(t, ff, nil, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1.2",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=0.7", "-c:v", "libx264",
		"-threads", "1", "-bf", "2", "-c:a", "aac", "-y", filepath.Join(dir, file))
	s, fanout, cancel := startLiveTestSource(t, config.VirtualSource{File: file, VideoCodec: codec, Audio: "g711a", Width: width, Height: height, FPS: fps, BitrateKbps: 500})
	reserved, ok := fanout.Reserve(t.Context())
	if !ok {
		t.Fatal("PS reservation rejected")
	}
	defer reserved.Stop()
	blocked, ok := fanout.Reserve(t.Context())
	if !ok {
		t.Fatal("second PS reservation rejected")
	}
	defer blocked.Stop()
	time.Sleep(100 * time.Millisecond)
	if s.PID() != 0 || s.Starts() != 0 {
		t.Fatal("inactive reservations started the encoder")
	}
	units, ok := fanout.ReserveUnits(t.Context())
	if !ok {
		t.Fatal("AU reservation rejected")
	}
	defer units.Stop()
	reserved.Start()
	blocked.Start() // exercise slow-subscriber isolation as it remains undrained
	units.Start()
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	var program bytes.Buffer
	first := nextLiveFrame(t, ctx, reserved)
	peer := nextLiveFrame(t, ctx, blocked)
	if !first.Marker || !first.Random || !first.Discontinuity || !bytes.HasPrefix(first.Payload, []byte{0, 0, 1, 0xba}) ||
		len(peer.Payload) == 0 || &first.Payload[0] != &peer.Payload[0] {
		first.Release()
		peer.Release()
		t.Fatal("PS subscribers did not receive the same random-access buffer")
	}
	program.Write(first.Payload)
	first.Release()
	peer.Release()
	var video, audio int
	var last, lastAudio int64 = -1, -1
	var onset, lastVideoAt time.Time
	var maxGap time.Duration
	var maxSync int64
	var loud, quiet bool
	var psVideo int = 1
	const pictures = 30
	for video < pictures || psVideo < pictures {
		select {
		case <-ctx.Done():
			t.Fatalf("media stalled: AU %d, audio %d, PS %d; state %+v", video, audio, psVideo, s.Snapshot())
		case frame := <-reserved.C:
			if psVideo < pictures {
				program.Write(frame.Payload)
				if frame.Marker {
					psVideo++
				}
			}
			frame.Release()
		case frame := <-units.C:
			u := *frame.Unit
			if u.IsVideo() {
				if video == 0 {
					onset = u.Received
					if !u.DecodableKeyframe() || !u.Discontinuity {
						t.Errorf("first picture lacks IDR or parameter sets")
					}
				} else {
					if u.PTS90k-last != 90000/fps || u.Discontinuity {
						t.Errorf("video discontinuity at %d: previous %d, next %d", video, last, u.PTS90k)
					}
					maxGap = max(maxGap, u.Received.Sub(lastVideoAt))
				}
				if video%fps == 0 && !u.DecodableKeyframe() || u.PTS90k != u.DTS90k {
					t.Fatalf("picture %d lacks headers at GOP boundary or has reordered timestamps", video)
				}
				last, lastVideoAt, video = u.PTS90k, u.Received, video+1
			} else {
				if u.Codec != media.CodecG711A || len(u.Payload) != 160 || lastAudio >= 0 && u.PTS90k-lastAudio != 1800 {
					t.Errorf("invalid PCMA packet at %d after %d", u.PTS90k, lastAudio)
				}
				if last >= 0 {
					maxSync = max(maxSync, u.PTS90k-last, last-u.PTS90k)
				}
				if u.PTS90k >= 90000*12/10 && u.PTS90k%108000 < 54000 {
					loud = loud || !allBytesEqual(u.Payload)
				}
				if u.PTS90k%108000 >= 90000*9/10 {
					quiet = quiet || allBytesEqual(u.Payload)
				}
				lastAudio, audio = u.PTS90k, audio+1
			}
			frame.Release()
		}
	}
	if maxGap > 300*time.Millisecond || lastVideoAt.Sub(onset) < 2700*time.Millisecond || maxSync > 9900 || !loud || !quiet {
		t.Fatalf("cadence or audio failed: interval %s, span %s, PTS skew %d, tone=%v, silence=%v",
			maxGap, lastVideoAt.Sub(onset), maxSync, loud, quiet)
	}
	if audio < 135 || s.Starts() != 1 || s.PID() == 0 || blocked.QueueStats().Overflows == 0 {
		t.Fatalf("worker or slow-client guard failed: %d audio, %d starts, pid=%d, queue=%+v", audio, s.Starts(), s.PID(), blocked.QueueStats())
	}
	status := s.Snapshot()
	if status.VirtualProgram.VideoCodec != codec || status.Width != width || status.Height != height || status.GOP != fps ||
		status.Depth != 8 || status.Level == 0 || status.CodecParameter == "" ||
		codec == "h265" && (status.Codec != "H265" || status.Profile != 1) ||
		codec == "h264" && (status.Codec != "H264" || status.Profile != 66) {
		t.Fatalf("incorrect program diagnostics: %+v", status.Video)
	}
	units.Stop()
	reserved.Stop()
	blocked.Stop()
	decoded := liveCommand(t, ff, &program, "-loglevel", "error", "-threads", "1", "-f", "mpeg", "-i", "pipe:0",
		"-map", "0:v:0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	const pixels = width * height
	const frameSize = pixels * 3 / 2
	if len(decoded) != pictures*frameSize {
		t.Fatalf("PS decoded %d pictures, expected %d", len(decoded)/frameSize, pictures)
	}
	// Compare the luma plane across the same phase of consecutive loops and
	// a different phase to catch repeated still frames and bad loop offsets.
	firstPicture := decoded[:pixels]
	changed := pixelDistance(firstPicture, decoded[5*frameSize:5*frameSize+pixels])
	samePhase := pixelDistance(firstPicture, decoded[12*frameSize:12*frameSize+pixels])
	if changed < 3 || samePhase >= changed/2 {
		t.Fatalf("incorrect decoded loop phase: different %f, repeated %f", changed, samePhase)
	}
	t.Logf("PS decoded %d changing pictures; %d G.711 packets; maximum frame interval %s, A/V skew %s",
		pictures, audio, maxGap, time.Duration(maxSync)*time.Second/90000)
	waitForLiveCleanup(t, s, scratch)
	resumed, ok := fanout.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("re-subscription rejected")
	}
	defer resumed.Stop()
	frame := nextLiveFrame(t, ctx, resumed)
	if frame.Unit == nil || !frame.Random || !frame.Discontinuity || frame.Unit.PTS90k <= last {
		t.Errorf("restarted source lost monotonic keyframe boundary after PTS %d: %+v", last, frame.Unit)
	}
	frame.Release()
	if s.Starts() != 2 {
		t.Fatalf("expected precisely two encoder lifetimes, got %d", s.Starts())
	}
	if gap := s.Snapshot().MaxInputGapMS; gap >= 1000 {
		t.Fatalf("idle source lifetime was counted as a frame gap: %d ms", gap)
	}
	cancel()
	waitForLiveCleanup(t, s, scratch)
}

func TestStillImageProducesLowRatePicturesAndSilentPCMU(t *testing.T) {
	ff, dir, scratch := liveTestEnvironment(t, false)
	imageFile, err := os.Create(filepath.Join(dir, "card.png"))
	if err != nil {
		t.Fatal(err)
	}
	still := image.NewRGBA(image.Rect(0, 0, 80, 48))
	for y := range 48 {
		for x := range 80 {
			fill := color.RGBA{40, 210, 50, 255}
			if x < 40 {
				fill = color.RGBA{0, 0, 0, 255}
			}
			still.SetRGBA(x, y, fill)
		}
	}
	if err := png.Encode(imageFile, still); err != nil {
		imageFile.Close()
		t.Fatal(err)
	}
	if err := imageFile.Close(); err != nil {
		t.Fatal(err)
	}
	s, fanout, cancel := startLiveTestSource(t, config.VirtualSource{File: "card.png", Audio: "g711u", Width: 160, Height: 96, FPS: 1, BitrateKbps: 100})
	units, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("AU subscription rejected")
	}
	defer units.Stop()
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	var video, audio int
	var previous int64 = -1
	var data bytes.Buffer
	for video < 3 {
		frame := nextLiveFrame(t, ctx, units)
		u := frame.Unit
		if u.IsVideo() {
			if !u.Random || previous >= 0 && u.PTS90k-previous != 90000 {
				t.Errorf("invalid 1 fps random access or PTS: %d after %d", u.PTS90k, previous)
			}
			previous = u.PTS90k
			data.Write(u.AnnexB())
			video++
		} else {
			var pcm g711.Mulaw
			pcm.Unmarshal(u.Payload)
			if u.Codec != media.CodecG711U || len(pcm) != 320 || !allBytesEqual(pcm) || pcm[0] != 0 {
				t.Error("expected 20 ms of silent PCMU")
			}
			audio++
		}
		frame.Release()
	}
	if audio < 95 || s.PID() != 0 || s.Starts() != 1 {
		t.Fatalf("not continuously serving image/audio: %d audio, state %+v", audio, s.Snapshot())
	}
	if staged, err := os.ReadDir(scratch); err != nil || len(staged) != 0 {
		t.Fatalf("still retained a staged copy on air: %v, %v", staged, err)
	}
	const pixels = 160 * 96
	const frameSize = pixels * 3 / 2
	decoded := liveCommand(t, ff, &data, "-loglevel", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-threads", "1",
		"-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	if len(decoded) != 3*frameSize {
		t.Fatalf("decoded %d still frames, expected 3", len(decoded)/frameSize)
	}
	for i := range 3 {
		frame := decoded[i*frameSize : i*frameSize+pixels]
		if frame[20*160+10] > 25 || frame[20*160+130] < 90 || pixelDistance(decoded[:pixels], frame) > 1 {
			t.Errorf("still frame %d differs from the source image", i)
		}
	}
	cancel()
	waitForLiveCleanup(t, s, scratch)
}

func TestVideoOnlyContainersLoopWithConfiguredAudio(t *testing.T) {
	for _, tc := range []struct {
		file, audio string
		silence     bool
	}{
		{file: "clip.ts", audio: "mute"},
		{file: "clip.mkv", audio: "g711u", silence: true},
	} {
		t.Run(tc.file, func(t *testing.T) {
			ff, directory, scratch := liveTestEnvironment(t, true)
			liveCommand(t, ff, nil, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=0.8",
				"-c:v", "libx264", "-threads", "1", "-bf", "2", "-an", filepath.Join(directory, tc.file))
			source, fanout, cancel := startLiveTestSource(t, config.VirtualSource{
				File: tc.file, Width: 160, Height: 96, FPS: 10, BitrateKbps: 500, Audio: tc.audio,
			})
			units, ok := fanout.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("AU subscription rejected")
			}
			defer units.Stop()
			ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
			defer stop()
			var data bytes.Buffer
			var video, audio int
			var lastAudioPTS int64 = -1
			var lastVideo time.Time
			var maxGap time.Duration
			const pictures = 21
			for video < pictures {
				frame := nextLiveFrame(t, ctx, units)
				u := frame.Unit
				if u.IsVideo() {
					if u.PTS90k != int64(video)*9000 || u.Discontinuity != (video == 0) {
						t.Errorf("video %d unexpectedly resumed at %d", video, u.PTS90k)
					}
					if !lastVideo.IsZero() {
						maxGap = max(maxGap, u.Received.Sub(lastVideo))
					}
					lastVideo = u.Received
					data.Write(u.AnnexB())
					video++
				} else {
					if !tc.silence || u.Codec != media.CodecG711U || len(u.Payload) != 160 || u.Payload[0] != 0xff || !allBytesEqual(u.Payload) ||
						lastAudioPTS >= 0 && u.PTS90k-lastAudioPTS != 1800 {
						t.Errorf("invalid audio packet at %d", u.PTS90k)
					}
					lastAudioPTS = u.PTS90k
					audio++
				}
				frame.Release()
			}
			if maxGap > 300*time.Millisecond || source.Starts() != 1 || tc.silence && audio < 95 {
				t.Fatalf("non-continuous output: gap %s, starts %d, audio %d", maxGap, source.Starts(), audio)
			}
			const pixels = 160 * 96
			const frameSize = pixels * 3 / 2
			decoded := liveCommand(t, ff, &data, "-loglevel", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0",
				"-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
			if len(decoded) != pictures*frameSize {
				t.Fatalf("decoded %d pictures, expected %d", len(decoded)/frameSize, pictures)
			}
			changed := pixelDistance(decoded[:pixels], decoded[5*frameSize:5*frameSize+pixels])
			if changed < 3 || pixelDistance(decoded[:pixels], decoded[16*frameSize:16*frameSize+pixels]) >= changed/2 {
				t.Fatal("decoded loop skipped its original picture phase")
			}
			t.Logf("decoded %d pictures over two wraps; %d audio packets, max interval %s", video, audio, maxGap)
			cancel()
			waitForLiveCleanup(t, source, scratch)
		})
	}
}

func liveTestEnvironment(t *testing.T, probe bool) (ffmpeg, assets, scratch string) {
	t.Helper()
	ffmpeg, err := ffmpeginfo.Executable()
	if err != nil {
		t.Skip(err)
	}
	if probe && os.Getenv("STREAMBRIDGE_FFPROBE") == "" {
		if _, err := exec.LookPath("ffprobe"); err != nil {
			t.Skip("ffprobe unavailable")
		}
	}
	assets, scratch = t.TempDir(), t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", assets)
	key := "TMPDIR"
	if runtime.GOOS == "windows" {
		key = "TMP"
	}
	t.Setenv(key, scratch)
	return ffmpeg, assets, scratch
}

func startLiveTestSource(t *testing.T, spec config.VirtualSource) (*Source, *media.Fanout, context.CancelFunc) {
	t.Helper()
	fanout := media.NewFanout(32)
	source := New(config.Source{ID: "local", VirtualSource: &spec, IdleTimeoutSecs: 1, Reconnect: config.ReconnectConfig{
		MinDelay: 100 * time.Millisecond, MaxDelay: 200 * time.Millisecond,
	}}, 7, fanout, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Errorf("source exited: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("source worker did not stop")
		}
	})
	return source, fanout, cancel
}

func nextLiveFrame(t *testing.T, ctx context.Context, subscriber media.Subscriber) media.PSFrame {
	t.Helper()
	select {
	case frame, ok := <-subscriber.C:
		if !ok {
			t.Fatal("subscriber closed during playback")
		}
		return frame
	case <-ctx.Done():
		t.Fatal("timed out waiting for live frame")
		return media.PSFrame{}
	}
}

func waitForLiveCleanup(t *testing.T, s *Source, directory string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		files, err := os.ReadDir(directory)
		if err == nil && len(files) == 0 && s.PID() == 0 && s.Snapshot().State == "idle" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("worker or private staging did not clear: PID %d, state %s", s.PID(), s.Snapshot().State)
}

func liveCommand(t *testing.T, executable string, stdin *bytes.Buffer, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, args...)
	command.Env = ffmpeginfo.ChildEnv()
	if stdin != nil {
		command.Stdin = stdin
	}
	out, err := command.Output()
	if err != nil {
		if failed, ok := err.(*exec.ExitError); ok {
			t.Fatalf("FFmpeg: %v: %s", err, failed.Stderr)
		}
		t.Fatalf("FFmpeg: %v", err)
	}
	return out
}

func allBytesEqual(data []byte) bool {
	for _, sample := range data[1:] {
		if sample != data[0] {
			return false
		}
	}
	return true
}

func pixelDistance(a, b []byte) float64 {
	total := 0
	for i, first := range a {
		delta := int(first) - int(b[i])
		total += max(delta, -delta)
	}
	return float64(total) / float64(len(a))
}
