//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func cameraTone(t *testing.T, codec media.Codec, samples int) []byte {
	t.Helper()
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		v := int16(4200 * math.Sin(2*math.Pi*float64(i)*1000/8000))
		binary.BigEndian.PutUint16(pcm[i*2:], uint16(v))
	}
	var payload []byte
	var err error
	if codec == media.CodecG711A {
		payload, err = g711.Alaw(pcm).Marshal()
	} else {
		payload, err = g711.Mulaw(pcm).Marshal()
	}
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func toneStrength(u media.AccessUnit, hz float64) float64 {
	var pcm []byte
	if u.Codec == media.CodecG711A {
		var a g711.Alaw
		a.Unmarshal(u.Payload)
		pcm = a
	} else {
		var m g711.Mulaw
		m.Unmarshal(u.Payload)
		pcm = m
	}
	var x, y float64
	for i := range u.Payload {
		sample := float64(int16(binary.BigEndian.Uint16(pcm[2*i:])))
		phase := 2 * math.Pi * float64(i) * hz / 8000
		x += sample * math.Cos(phase)
		y += sample * math.Sin(phase)
	}
	return 2 * math.Hypot(x, y) / float64(len(u.Payload))
}

func TestSceneAudioPlayback(t *testing.T) {
	ff := ffmpeg(t)
	units := sample(t, media.CodecH264, "160x96", 70, 0, 20)
	dir := t.TempDir()
	scratch := t.TempDir()
	key := "TMPDIR"
	if runtime.GOOS == "windows" {
		key = "TMP"
	}
	t.Setenv(key, scratch)
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	// The visible clip lasts longer than the soundtrack. Use independent
	// tones so a returned camera packet cannot masquerade as asset audio.
	runCommand(t, exec.CommandContext(ctx, ff, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1.2", "-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=0.7", "-vf", "hue=h=120", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-c:a", "aac", "-ac", "2", "-y", filepath.Join(dir, "insert.mp4")))
	// Include B pictures and a transport stream with a nonzero PTS origin.
	for _, ext := range []string{"ts", "mkv"} {
		codec := "aac"
		if ext == "mkv" {
			codec = "pcm_s16le"
		}
		runCommand(t, exec.CommandContext(ctx, ff, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1.2",
			"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=0.7", "-vf", "hue=h=120", "-c:v", "libx264",
			"-threads", "1", "-bf", "2", "-c:a", codec, "-ac", "2", "-y", filepath.Join(dir, "insert."+ext)))
	}
	for _, tc := range []struct {
		name, mode           string
		camera               media.Codec
		mute, director, loop bool
	}{
		{"asset-alaw", "asset", media.CodecG711A, false, false, false},
		{"mix-mulaw", "mix", media.CodecG711U, false, true, false},
		{"video-only", "asset", "", false, false, false},
		{"mute-layer", "mute", media.CodecG711A, false, false, false},
		{"camera", "camera", media.CodecG711U, false, false, false},
		{"restore-mute", "asset", media.CodecG711A, true, true, false},
		{"loop-asset", "asset", media.CodecG711A, false, false, true},
		{"loop-mix", "mix", media.CodecG711U, false, true, true},
		{"loop-no-camera-audio", "asset", "", false, false, true},
		{"loop-mute", "mute", media.CodecG711A, false, false, true},
		{"loop-camera", "camera", media.CodecG711U, false, false, true},
		{"loop-ts", "asset", media.CodecG711A, false, false, true},
		{"loop-mkv", "mix", media.CodecG711U, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			spec := config.Filter{ID: "audio", Mute: tc.mute, Layers: []config.FilterLayer{
				{Type: "video", File: "insert.mp4", FullFrame: true, Audio: tc.mode, VideoLoop: tc.loop},
				{Type: "mask", X: 20, Y: 20, Width: 40, Height: 30},
			}}
			if tc.director {
				spec.Layers[0].Audio = "camera"
				spec.DirectorAudio = tc.mode
			}
			if tc.name == "loop-ts" || tc.name == "loop-mkv" {
				spec.Layers[0].File = "insert." + strings.TrimPrefix(tc.name, "loop-")
			}
			plan, err := config.CompileFilter(spec)
			if err != nil {
				t.Fatal(err)
			}
			input, output := media.NewFanout(256), media.NewFanout(512)
			if tc.camera != "" {
				input.SetAudioFormat(tc.camera, 8000, 1)
			}
			reader, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			defer reader.Stop()
			ps := output.Subscribe(ctx)
			defer ps.Stop()
			var processing Processing
			screen := &screen{processing: &processing, output: output, lastFrame: time.Now()}
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer processing.transition("idle")
				screen.serve(ctx, plan, input)
			}()
			waitActive(t, input, true)
			start := units[0].PTS90k
			voice := cameraTone(t, tc.camera, 200) // 25 ms; crosses FLV packet boundaries
			frames := 46
			if tc.loop {
				frames = len(units)
			}
			for i, u := range units[:frames] {
				u.Received = time.Now()
				input.PublishUnit(u)
				if tc.camera != "" {
					for j := 0; j < 2; j++ {
						pts := start + int64(i*2+j)*2250
						input.PublishUnit(media.AccessUnit{Codec: tc.camera, Received: time.Now(), PTS90k: pts, DTS90k: pts, Payload: voice})
					}
				}
				if tc.loop {
					if i == 24 {
						processing.Snapshot() // establish a sample for child CPU usage
					}
					time.Sleep(50 * time.Millisecond)
				} else {
					time.Sleep(17 * time.Millisecond)
				}
			}
			time.Sleep(120 * time.Millisecond)
			// Wait for the current publication to finish and drain both branches
			// before allowing another write. Stopping the worker flushes queues.
			screen.mu.Lock()
			au := make([]media.AccessUnit, 0, len(reader.C))
			for len(reader.C) > 0 {
				frame := <-reader.C
				au = append(au, *frame.Unit)
				frame.Release()
			}
			var psCount int
			for len(ps.C) > 0 {
				frame := <-ps.C
				frame.Release()
				psCount++
			}
			screen.mu.Unlock()
			if psCount != len(au) {
				t.Fatalf("PS and AU counts differ: %d/%d", psCount, len(au))
			}
			var video []media.AccessUnit
			var lastVideo, lastAudio, maxSkew, maxGap, tailSkew int64
			var early, late, restored int
			for _, u := range au {
				if u.IsVideo() {
					if len(video) == 0 && (!u.Random || u.PTS90k != start) || len(video) > 0 && u.PTS90k-lastVideo != 4500 {
						t.Fatalf("broken video timeline after %d pictures: %d", len(video), u.PTS90k-lastVideo)
					}
					lastVideo = u.PTS90k
					video = append(video, u)
					continue
				}
				if len(video) == 0 || u.PTS90k <= lastAudio || u.PTS90k != u.DTS90k || (tc.camera != "" && u.Codec != tc.camera) || (tc.camera == "" && u.Codec != media.CodecG711A) {
					t.Fatalf("invalid audio timestamp or format at %d: %v", u.PTS90k-start, u.Codec)
				}
				if lastAudio != 0 {
					maxGap = max(maxGap, u.PTS90k-lastAudio)
				}
				lastAudio = u.PTS90k
				skew := max(u.PTS90k-lastVideo, lastVideo-u.PTS90k)
				ms := (u.PTS90k - start) / 90
				if tc.loop {
					if ms >= int64(frames*50) {
						// The fixture holds the last picture during collection.
						// Measure that tail separately from active playback.
						tailSkew = max(tailSkew, skew)
						continue
					}
					ms %= 1200
				}
				maxSkew = max(maxSkew, skew)
				camera, asset := toneStrength(u, 1000), toneStrength(u, 400)
				switch {
				case ms < 1200 && tc.mode == "mute":
					t.Fatalf("muted layer leaked audio at %dms", ms)
				case ms >= 100 && ms < 600:
					early++
					if (camera > 900) != (tc.mode == "mix" || tc.mode == "camera") || (asset > 700) != (tc.mode == "mix" || tc.mode == "asset") {
						t.Fatalf("wrong audio at %dms: camera=%.0f asset=%.0f", ms, camera, asset)
					}
				case ms >= 850 && ms < 1150:
					late++
					if asset > 100 || (camera > 900) != (tc.mode == "mix" || tc.mode == "camera") {
						t.Fatalf("short-track handling at %dms (absolute %d, last video %d): camera=%.0f asset=%.0f", ms, (u.PTS90k-start)/90, (lastVideo-start)/90, camera, asset)
					}
				case ms >= 1200:
					restored++
					if tc.mute || tc.camera == "" || camera < 3500 || asset > 100 {
						t.Fatalf("bad restoration at %dms: camera=%.0f asset=%.0f", ms, camera, asset)
					}
				}
			}
			t.Logf("video=%d active=%d short-track=%d restored=%d max audio gap=%dms max AV skew=%dms tail AV skew=%dms", len(video), early, late, restored, maxGap/90, maxSkew/90, tailSkew/90)
			if len(video) < frames-4 || maxGap > 4500 || maxSkew > 10800 || tailSkew > 22500 {
				t.Fatal("scene audio/video continuity")
			}
			if tc.loop {
				stats := processing.Snapshot()
				t.Logf("starts=%d max wall time between pictures=%dms child working set=%.1fMiB", stats.Starts, stats.MaxGapMS, stats.RSSMiB)
				if stats.CPUPercent != nil {
					t.Logf("child CPU %.1f%% of a logical core", *stats.CPUPercent)
				}
				if stats.Starts != 1 || stats.PID == 0 || stats.MaxGapMS > 250 {
					t.Fatalf("loop worker stalled or restarted: %+v", stats)
				}
				if tc.mode != "mute" && (early < 54 || late < 24) || restored != 0 {
					t.Fatal("missing audio during loop or unexpected restoration")
				}
			} else if tc.mode != "mute" && (early < 18 || late < 10) || !tc.mute && tc.camera != "" && restored < 20 {
				t.Fatal("finite clip audio did not play and restore")
			}
			reader.Stop()
			ps.Stop()
			waitActive(t, input, false)
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("clip worker was retained")
			}
			if stats := processing.Snapshot(); stats.PID != 0 || stats.State != "idle" || stats.InputQueue.QueuedFrames != 0 {
				t.Fatalf("worker state retained after cancellation: %+v", stats)
			}
			if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
				t.Fatalf("worker staging was retained: %d files, %v", len(files), err)
			}
			pixels := decodePictures(t, video, 160, 96)
			size := 160 * 96 * 3 / 2
			for i := range video {
				checkPixel(t, pixels[i*size:], 160, 30, 30, 16)
			}
			picture := func(i int) []byte { return pixels[i*size : (i+1)*size] }
			if difference(picture(4), picture(14)) < 2 {
				t.Fatal("clip motion missing")
			}
			if tc.loop {
				// Asset 10 fps over a 20 fps camera. Check successive clip
				// phases across two seeks, including the padded silence tail.
				for i := 24; i < len(video); i++ {
					if diff := difference(picture(i%24), picture(i)); diff > 3 {
						t.Fatalf("looped picture %d differs from its phase by %d", i, diff)
					}
				}
			} else if difference(picture(14), picture(35)) < 15 {
				t.Fatal("camera restoration missing")
			}
		})
	}
}

func TestSceneLoopCancellationAndRecovery(t *testing.T) {
	ff := ffmpeg(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	runCommand(t, exec.CommandContext(t.Context(), ff, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1",
		"-an", "-c:v", "libx264", "-threads", "1", "-y", filepath.Join(dir, "silent.mp4")))
	layer := config.FilterLayer{Type: "video", File: "silent.mp4", FullFrame: true, VideoLoop: true}
	staged, err := prepareAssets(t.Context(), config.Filter{ID: "loop", Layers: []config.FilterLayer{layer}}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.close()
	source := assetName(0, layer)
	loop := filepath.Join(staged.dir, loopAssetName)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := stageLoop(ctx, staged, source, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored caller cancellation: %v", err)
	}
	if err := stageLoop(t.Context(), staged, source, true); err == nil {
		t.Fatal("normalized missing audio track")
	}
	if _, err := os.Stat(loop); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed normalization retained a partial clip: %v", err)
	}
	t.Run("cancel running normalization", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("controlled child requires POSIX shell")
		}
		path := filepath.Join(t.TempDir(), "ffmpeg")
		if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf partial > "+loopAssetName+"\nexec sleep 20\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STREAMBRIDGE_FFMPEG", path)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		var runErr error
		go func() {
			defer close(done)
			runErr = stageLoop(ctx, staged, source, false)
		}()
		defer func() {
			cancel()
			<-done
		}()
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		poll := time.NewTicker(5 * time.Millisecond)
		defer poll.Stop()
		for {
			if _, err := os.Stat(loop); err == nil {
				break
			}
			select {
			case <-done:
				t.Fatalf("normalization stopped before creating its file: %v", runErr)
			case <-deadline.C:
				t.Fatal("normalization did not create its file")
			case <-poll.C:
			}
		}
		cancel()
		select {
		case <-done:
			if !errors.Is(runErr, context.Canceled) {
				t.Fatalf("ignored running cancellation: %v", runErr)
			}
		case <-time.After(time.Second):
			t.Fatal("normalization child was retained")
		}
		if _, err := os.Stat(loop); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("canceled normalization retained a partial clip: %v", err)
		}
	})
	if err := stageLoop(t.Context(), staged, source, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(staged.dir, source)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful normalization retained the original staging copy: %v", err)
	}
	if _, err := os.Stat(loop); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "silent.mp4")); err != nil {
		t.Fatalf("original catalog file was not preserved: %v", err)
	}
}

func TestLoopAudioFLVWrapAndQueueBounds(t *testing.T) {
	// Simulate packet tags on either side of FFmpeg's signed 31-bit clock.
	const beforeWrap = 2147483640 // last 20 ms tick before wrap
	var stream bytes.Buffer
	stream.Write([]byte{'F', 'L', 'V', 1, 5, 0, 0, 0, 9, 0, 0, 0, 0})
	for _, stamp := range []int64{beforeWrap, 12, 32} {
		stream.Write([]byte{8, 0, 0, 2, byte(stamp >> 16), byte(stamp >> 8), byte(stamp), byte(stamp >> 24), 0, 0, 0})
		stream.Write([]byte{0x70, 0xd5, 0, 0, 0, 13})
	}
	clip := &clipAudio{loop: true, codec: media.CodecG711A, next: beforeWrap / 20}
	timeline := &timeline{clip: clip}
	var count int64
	err := readEncoded(&stream, clip.codec, func(unit media.AccessUnit) error {
		if want := (beforeWrap + count*20) * 90; want != unit.PTS90k || want != unit.DTS90k {
			t.Fatalf("clock wrapped at packet %d: %d, want %d", count, unit.PTS90k, want)
		}
		count++
		return timeline.clipSound(unit)
	})
	if !errors.Is(err, io.EOF) || count != 3 {
		t.Fatalf("decoded %d packets: %v", count, err)
	}
	tooFar := media.AccessUnit{PTS90k: (clip.next + int64(len(clip.packets))) * packetTicks, Payload: []byte{0xd5}}
	if err := timeline.clipSound(tooFar); !errors.Is(err, errBehind) {
		t.Fatalf("growing past the bounded queue: %v", err)
	}
}

func TestSceneCameraAudioStartsWithFirstPicture(t *testing.T) {
	// A live-duration threshold can replace this rendition immediately after
	// the first IDR. The two tracks need not share an exact clock origin.
	for _, tc := range []struct {
		name   string
		codec  media.Codec
		offset int64
		late   bool
	}{
		{"queued", media.CodecG711A, 11, false},
		{"after-video", media.CodecG711U, packetTicks - 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				output := media.NewFanout(4)
				sub, ok := output.SubscribeUnits(t.Context())
				if !ok {
					t.Fatal("subscribe")
				}
				defer sub.Stop()
				const first = 270000
				now := time.Now()
				line := &timeline{screen: &screen{output: output}, audioCodec: tc.codec, firstPTS: first, cameraAfter: first}
				queue := func(pts int64) {
					t.Helper()
					if err := line.sound(media.AccessUnit{Codec: tc.codec, Payload: cameraTone(t, tc.codec, samplesPerPacket),
						PTS90k: pts, DTS90k: pts, Received: now}); err != nil {
						t.Fatal(err)
					}
				}
				queue(first - 1)
				if !tc.late {
					queue(first + tc.offset)
					queue(first + tc.offset + packetTicks)
				}
				if len(sub.C) != 0 {
					t.Fatal("audio preceded the initial IDR")
				}
				line.lastPTS, line.lastOutput = first, now
				if err := line.drainAudio(now, first); err != nil {
					t.Fatal(err)
				}
				if tc.late {
					queue(first + tc.offset)
					queue(first + tc.offset + packetTicks)
				}
				if len(sub.C) != 1 || len(line.audio) != 1 {
					t.Fatalf("first IDR: got %d published and %d pending packets, want one each", len(sub.C), len(line.audio))
				}
				frame := <-sub.C
				defer frame.Release()
				if u := frame.Unit; u.PTS90k != first+tc.offset || u.DTS90k != u.PTS90k || u.Codec != tc.codec || toneStrength(*u, 1000) < 1000 {
					t.Fatal("first G.711 packet was altered")
				}
			})
		})
	}
}

func TestSceneMixWaitsForCameraSamples(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecG711A, media.CodecG711U} {
		t.Run(string(codec), func(t *testing.T) {
			mix, err := mixAlaw()
			silence := byte(0xd5)
			if codec == media.CodecG711U {
				mix, err = mixMulaw()
				silence = 0xff
			}
			if err != nil {
				t.Fatal(err)
			}
			output := media.NewFanout(16)
			sub, ok := output.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			receive := func() media.PSFrame {
				t.Helper()
				select {
				case frame := <-sub.C:
					return frame
				default:
					t.Fatal("expected an audio packet")
					return media.PSFrame{}
				}
			}
			const start = 90_000
			const phase = 3300 * 90
			pts := int64(start + phase)
			now := time.Now()
			clip := &clipAudio{codec: codec, next: phase / packetTicks, loop: true, mix: mix}
			timeline := &timeline{screen: &screen{output: output}, firstPTS: start, lastPTS: pts, lastOutput: now,
				audioCodec: codec, rate: 8000, channels: 1, clip: clip}
			asset := func(stamp int64) {
				t.Helper()
				quiet := bytes.Repeat([]byte{silence}, samplesPerPacket)
				if err := timeline.clipSound(media.AccessUnit{PTS90k: stamp - start, Payload: quiet}); err != nil {
					t.Fatal(err)
				}
			}
			asset(pts)
			if err := timeline.drainClip(now, pts); err != nil {
				t.Fatal(err)
			}
			if len(sub.C) != 0 {
				t.Fatal("short soundtrack tail was emitted before the matching camera packet")
			}
			// A G.711 packet that starts before this tag can cover the entire
			// 20 ms tag. A partial packet does not yet close its sample window.
			pushCamera := func(stamp int64, size int) {
				t.Helper()
				if err := timeline.sound(media.AccessUnit{Codec: codec, PTS90k: stamp, Received: now, Payload: cameraTone(t, codec, size)}); err != nil {
					t.Fatal(err)
				}
			}
			pushCamera(pts-5*90, 120) // through +10 ms
			if len(sub.C) != 0 {
				t.Fatal("partially covered camera tag was published early")
			}
			pushCamera(pts+10*90, 160) // through +30 ms
			frame := receive()
			if unit := *frame.Unit; unit.PTS90k != pts || toneStrength(unit, 1000) < 900 {
				frame.Release()
				t.Fatal("late, in-budget camera samples were lost")
			}
			frame.Release()
			// The source now loses audio. A clock deadline must keep the
			// soundtrack flowing even though no subsequent camera AU arrives.
			pts += packetTicks
			asset(pts)
			timeline.lastOutput = now
			if err := timeline.drainClip(now, pts); err != nil {
				t.Fatal(err)
			}
			if len(sub.C) != 0 {
				t.Fatal("missing camera samples bypassed the deadline")
			}
			if err := timeline.drainClip(now.Add(80*time.Millisecond), pts+80*90); err != nil {
				t.Fatal(err)
			}
			frame = receive()
			if unit := *frame.Unit; unit.PTS90k != pts || len(unit.Payload) != samplesPerPacket {
				frame.Release()
				t.Fatal("audio recovery stalled or changed the next tag timeline")
			}
			frame.Release()
			pushCamera(pts, samplesPerPacket)
			if len(sub.C) != 0 {
				t.Fatal("camera audio after the deadline republished the packet")
			}
		})
	}
}

func TestSceneAudioRejectsMissingTrack(t *testing.T) {
	ff := ffmpeg(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	runCommand(t, exec.CommandContext(t.Context(), ff, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1", "-an", "-c:v", "libx264", "-threads", "1", "-y", filepath.Join(dir, "silent.mp4")))
	layer := config.FilterLayer{Type: "video", File: "silent.mp4", FullFrame: true}
	spec := config.Filter{ID: "silent", DirectorScenes: []config.DirectorScene{{ID: "insert", Audio: "mix", Layers: []config.FilterLayer{layer}}}}
	if err := Check(spec); err == nil || !strings.Contains(err.Error(), "audio track") {
		t.Fatalf("unusable inactive scene accepted: %v", err)
	}
	spec.DirectorScenes = nil
	layer.Audio = "asset"
	spec.Layers = []config.FilterLayer{layer}
	if _, err := prepareAssets(t.Context(), spec, false); err == nil || !strings.Contains(err.Error(), "audio track") {
		t.Fatalf("missing staged track accepted: %v", err)
	}
}
