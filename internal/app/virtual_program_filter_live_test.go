//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestFileProgramRebindKeepsGBRTSPAndRecording(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const pattern = "testsrc2=s=160x96:r=10:d=8,drawbox=x=0:y=0:w=160:h=16:color=white:t=fill,drawbox=x=0:y=64:w=160:h=32:color=black:t=fill"
	fixture := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", pattern,
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=8", "-c:v", "libx264", "-threads", "1", "-g", "10", "-bf", "2", "-c:a", "pcm_alaw", filepath.Join(root, "program.mkv"))
	if out, err := fixture.CombinedOutput(); err != nil {
		t.Fatalf("generate program video: %v (%s)", err, out)
	}
	platform := assetTestPlatform{t: t, udp: virtualUDP(t), sipAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}}
	route := config.RTSPOutput{Path: "/program", Username: rand.Text(), Password: rand.Text()}
	archive := t.TempDir()
	profile := func(id string, x int) config.Filter {
		return config.Filter{ID: id, Layers: []config.FilterLayer{
			{Type: "mask", X: x, Width: 28, Height: 16},
			{Type: "text", Text: "{{program.label}}", X: 12, Y: 68, Size: 18},
		}}
	}
	const title = "WWWWWW"
	cfg := config.Config{
		LogLevel: "error", RTSPListen: fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		SIP:     config.SIPConfig{ListenAddress: platform.sipAddr.String(), RTPListenIP: "127.0.0.1"},
		Filters: []config.Filter{profile("left", 0), profile("right", 132)},
		// This test requires three complete segments even on slow disks. Queue
		// expiry during a blocking Sync is tested separately by the recorder.
		Sources: []config.Source{{ID: "local", IdleTimeoutSecs: 1, QueueSize: 128, QueueMaxMS: 2000,
			VirtualSource: &config.VirtualSource{Audio: "g711a", Width: 160, Height: 96, FPS: 10, BitrateKbps: 400,
				Playlist: []config.VirtualItem{{File: "program.mkv", Filter: "left", Variables: config.ProgramVariables{"label": title}}}},
			History:     config.HistoryConfig{Enabled: true, Seconds: 10, MaxMiB: 4, MaxFrames: 300},
			Recording:   config.RecordingConfig{Directory: archive, LoopSegmentSeconds: 5, MaxMiB: 4, MaxFiles: 8},
			RTSPOutputs: []config.RTSPOutput{route},
			Targets: []config.Platform{{ID: "gb", Server: platform.udp.LocalAddr().String(), ServerID: "server", Domain: "test",
				DeviceID: "asset-device", ChannelID: "asset-video", Username: rand.Text(), Password: rand.Text()}},
		}},
	}.WithDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(&cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- gateway.runManager(cancel) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	platform.register()
	in := gateway.inputs["local"]
	recorder := in.recorder
	client, capture := setupAssetRTSP(t, cfg.RTSPListen, route, media.CodecH264, true)
	capture.play(t, client)
	defer client.Close()
	receiver := virtualUDP(t)
	if err := receiver.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	call := &privateGBCall{assetTestPlatform: platform, id: "program-layers", ssrc: 100000011}
	call.invite(receiver, 200)
	call.ack()
	collect := func(completed uint64) {
		t.Helper()
		// GB can keep playing while the recorder syncs the preceding segment.
		// Let the current recording fill before invalidating its queue again.
		for n := len(call.video) + 6; len(call.video) < n; {
			receivePrivateGB(t, receiver, call)
			if recorder.Stats().LoopSegments < completed {
				n = max(n, len(call.video)+4)
			}
		}
		capture.mu.Lock()
		frames := capture.frames
		capture.mu.Unlock()
		t.Logf("GB=%d RTSP=%d published=%d recorder=%+v", len(call.video), frames, in.virtual.Snapshot().VideoFrames, recorder.Stats())
	}
	apply := func(label string) {
		t.Helper()
		capture.mu.Lock()
		capture.audioCut = true
		capture.mu.Unlock()
		history := gateway.HistoryReplayContext("local")
		if history == nil || history.Err() != nil || len(in.source.History.SnapshotAll()) == 0 {
			t.Fatal("no live replay generation before rebind")
		}
		next := cfg.WithDefaults()
		item := &next.Sources[0].VirtualSource.Playlist[0]
		item.Filter, item.Variables["label"] = "right", label
		if err := next.Validate(); err != nil {
			t.Fatal(err)
		}
		if RequiresRestart(gateway.cfg, &next) {
			t.Fatal("file template rebind requires recorder restart")
		}
		if err := gateway.configure(&next); err != nil {
			t.Fatal(err)
		}
		if gateway.inputs["local"] != in || in.recorder != recorder || history.Err() == nil {
			t.Fatal("replaced input or recorder, or failed to revoke previous replay generation")
		}
	}
	collect(0)
	apply(title) // change binding only
	collect(1)
	apply("I") // change item-local text only
	collect(2)
	call.send(call.message(sip.BYE, 2))
	call.expectResponse(200, sip.BYE)
	capture.wait(t, 3)
	client.Close()
	if in.virtual.Starts() != 3 || !in.source.Fanout.UnitsActive() || in.source.Fanout.PSActive() {
		t.Fatalf("expected one encoder per version, GB detached, recorder active. Starts=%d", in.virtual.Starts())
	}
	recorder.Close()
	if stats := recorder.Stats(); stats.LoopSegments != 3 || stats.FailedSegments != 0 || stats.ErrorCount != 0 {
		t.Fatalf("recording did not rotate cleanly across two changes: %+v", stats)
	}
	var gap, skew, audioGap time.Duration
	for i := 1; i < len(call.video); i++ {
		if call.video[i].pts-call.video[i-1].pts != 9000 {
			t.Fatalf("GB frame %d video timestamp step %d", i, call.video[i].pts-call.video[i-1].pts)
		}
		gap = max(gap, call.video[i].at.Sub(call.video[i-1].at))
		nearest := time.Second
		for _, sample := range call.audio {
			nearest = min(nearest, gbSceneDuration(gbSceneAbs(int32(sample.pts-call.video[i].pts))))
		}
		skew = max(skew, nearest)
	}
	var skips int
	for i := 1; i < len(call.audio); i++ {
		step := call.audio[i].pts - call.audio[i-1].pts
		if step < 1800 || step > 6*1800 || step%1800 != 0 {
			t.Fatalf("GB PCMA packet %d has timestamp step %d", i, step)
		}
		if step > 1800 {
			skips++
			if skips > 2 {
				t.Fatal("GB lost more than one partial audio interval per rebind")
			}
		}
		audioGap = max(audioGap, gbSceneDuration(int32(step)))
	}
	if gap > time.Second || skew > 40*time.Millisecond || capture.maxGap > time.Second || capture.err != nil {
		t.Fatalf("GB gap=%s A/V=%s RTSP gap=%s error=%v", gap, skew, capture.maxGap, capture.err)
	}
	verifyProgramBindings(t, ctx, ffmpeg, "mpeg", call.program.Bytes(), len(call.video))
	verifyProgramBindings(t, ctx, ffmpeg, "h264", capture.video.Bytes(), capture.frames)
	segments, err := filepath.Glob(filepath.Join(archive, "local", "loop-*.ps"))
	if err != nil || len(segments) != 3 {
		t.Fatalf("expected three finalized recordings, found %d: %v", len(segments), err)
	}
	for phase, segment := range segments {
		data, err := os.ReadFile(segment)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("recording %d bytes=%d PES video=%d audio=%d", phase, len(data), bytes.Count(data, []byte{0, 0, 1, 0xe0}), bytes.Count(data, []byte{0, 0, 1, 0xc0}))
		for i, frame := range decodeProgramBindings(t, ctx, ffmpeg, "mpeg", data, 0) {
			if actual := bindingPhase(frame); actual != phase {
				t.Fatalf("recording %d, frame %d belongs to revision %d", phase, i, actual)
			}
		}
	}
	t.Logf("GB %d pictures, %d PCMA packets, first %s, longest video gap %s, biggest audio PTS step %s, A/V %s. RTSP %d pictures, %d PCMA packets, longest video gap %s, biggest audio PTS step %s", len(call.video), len(call.audio), call.video[0].at.Sub(call.acked), gap, audioGap, skew, capture.frames, capture.audio, capture.maxGap, time.Duration(capture.maxAudioStep)*time.Second/8000)
	cancel()
	platform.register()
}

func verifyProgramBindings(t *testing.T, ctx context.Context, ffmpeg, format string, data []byte, count int) {
	t.Helper()
	var phases [3]int
	var prior []byte
	var previousPhase int
	for i, frame := range decodeProgramBindings(t, ctx, ffmpeg, format, data, count) {
		movement := frame[20*160 : 62*160]
		if bytes.Equal(movement, prior) {
			t.Fatalf("%s frame %d repeated the previous picture", format, i)
		}
		prior = movement
		phase := bindingPhase(frame)
		if phase < previousPhase {
			t.Fatalf("%s frame %d missing protection, incorrect text or reversed phase %d", format, i, phase)
		}
		phases[phase]++
		previousPhase = phase
	}
	if phases[0] < 3 || phases[1] < 3 || phases[2] < 3 {
		t.Fatalf("%s too few moving frames per applied revision: %v", format, phases)
	}
}

func decodeProgramBindings(t *testing.T, ctx context.Context, ffmpeg, format string, data []byte, count int) [][]byte {
	t.Helper()
	decoder := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-f", format, "-i", "pipe:0", "-an", "-vsync", "0", "-threads", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = bytes.NewReader(data)
	pixels, err := decoder.Output()
	const area = 160 * 96
	if err != nil || len(pixels) < 3*area || len(pixels)%area != 0 || count != 0 && len(pixels) != count*area {
		t.Fatalf("decode program %s: %v, bytes=%d expected frames=%d", format, err, len(pixels), count)
	}
	frames := make([][]byte, 0, len(pixels)/area)
	for i := 0; i < len(pixels); i += area {
		frames = append(frames, pixels[i:i+area])
	}
	return frames
}

func bindingPhase(frame []byte) int {
	left, right := frame[8*160+12], frame[8*160+145]
	var ink int
	for _, pixel := range frame[64*160:] {
		if pixel > 128 {
			ink++
		}
	}
	switch {
	case left < 30 && right > 225 && ink > 200:
		return 0
	case left > 225 && right < 30 && ink > 200:
		return 1
	case left > 225 && right < 30 && ink > 0 && ink < 100:
		return 2
	default:
		return -1
	}
}
