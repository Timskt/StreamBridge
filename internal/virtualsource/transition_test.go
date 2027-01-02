//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// At 10 fps the first and last pictures land on black and the middle
// four pictures are at the source level. Probe the actual H.264 stream,
// not a second invocation of the same set of filters as the reference.
var fadeLuma = [...]int{16, 71, 125, 180, 235, 235, 235, 235, 180, 126, 71, 16}

func fadeFixtures(t *testing.T, ff, directory string) {
	t.Helper()
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=white:s=80x48:r=10:d=1.2",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=1.2", "-c:v", "libx264", "-threads", "1", "-g", "12", "-bf", "2", "-c:a", "aac", filepath.Join(directory, "white.mp4"))
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=white:s=80x48", "-frames:v", "1", "-threads", "1", filepath.Join(directory, "white.png"))
}

func TestProgramFadesFileImageAndLiveInput(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	fadeFixtures(t, ff, directory)
	units := cameraFixture(t, ff, media.CodecH264, "color=c=white:", 10, 5)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{
			{File: "white.mp4", DurationMS: 1200, FadeInMS: 400, FadeOutMS: 400},
			{File: "white.png", DurationMS: 1200, FadeInMS: 400, FadeOutMS: 400},
			{Source: "camera", Filter: "privacy", DurationMS: 1200, FadeInMS: 400, FadeOutMS: 400},
		},
		EndAction: "stop", Width: 80, Height: 48, FPS: 10, BitrateKbps: 210, Audio: "g711a",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	camera, raw := media.NewFanout(48), media.NewFanout(48)
	camera.SetAudioFormat(media.CodecG711U, 8000, 1)
	source.SetInputs(map[string]*media.Fanout{"camera/privacy": camera, "camera": raw})
	defer sendCamera(ctx, camera, units, 10, media.CodecG711U)()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures, sound bytes.Buffer
	var video, audio int
	var gap time.Duration
	var last time.Time
	for video < 3*len(fadeLuma) || audio < 180 {
		frame := nextLiveFrame(t, ctx, sub)
		u := *frame.Unit
		frame.Release()
		if raw.Active() || u.Placeholder {
			t.Fatal("output escaped its privacy branch or fell back to a slate")
		}
		if u.IsVideo() {
			if u.PTS90k != int64(video)*9000 || u.DTS90k != u.PTS90k || u.Discontinuity != (video == 0) || video%12 == 0 && !u.DecodableKeyframe() {
				t.Fatalf("video %d: pts=%d dts=%d boundary=%v idr=%v", video, u.PTS90k, u.DTS90k, u.Discontinuity, u.DecodableKeyframe())
			}
			if video > 0 {
				gap = max(gap, u.Received.Sub(last))
			}
			last = u.Received
			pictures.Write(u.AnnexB())
			video++
		} else {
			if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k != int64(audio)*1800 {
				t.Fatalf("audio %d: pts=%d codec=%s samples=%d", audio, u.PTS90k, u.Codec, len(u.Payload))
			}
			sound.Write(u.Payload)
			audio++
		}
	}
	waitForProgramEnd(t, source)
	stop()
	waitForLiveCleanup(t, source, scratch)
	if source.Starts() != 3 || camera.Active() || gap > 750*time.Millisecond || source.Snapshot().Retries != 0 {
		t.Fatalf("fade interrupted or leaked: starts=%d active=%v gap=%s retries=%d", source.Starts(), camera.Active(), gap, source.Snapshot().Retries)
	}
	decoded := decodeProgram(t, ff, &pictures, 80, 48, video)
	for i, frame := range decoded {
		want, got := fadeLuma[i%len(fadeLuma)], int(frame[24*80+40])
		if max(got-want, want-got) > 3 {
			t.Errorf("picture %d: luma %d, want %d", i, got, want)
		}
	}
	if !allBytesEqual(sound.Bytes()[60*160 : 120*160]) {
		t.Fatal("image leaked audio from the preceding video")
	}
	pcm := liveCommand(t, ff, &sound, "-v", "error", "-f", "alaw", "-ar", "8000", "-ac", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	for _, start := range []int{0, 120} {
		level := func(packet int) float64 {
			offset := 320 * (start + packet)
			v, _ := pcmStats(pcm[offset : offset+320])
			return v
		}
		mid := level(30)
		if mid < 100 || level(0) > mid*0.08 || level(59) > mid*0.08 || level(10)/mid < 0.46 || level(10)/mid > 0.58 || level(49)/mid < 0.46 || level(49)/mid > 0.58 {
			t.Errorf("wrong levels at %d: %.1f %.1f %.1f %.1f %.1f", start, level(0), level(10), mid, level(49), level(59))
		}
	}
	t.Logf("%d decoded pictures, %d PCMA packets, max gap %s", video, audio, gap)
}

func TestProgramFadesAcrossLiveInputReplacement(t *testing.T) {
	ff, _, scratch := liveTestEnvironment(t, false)
	units := cameraFixture(t, ff, media.CodecH264, "color=c=white:", 10, 5)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist:  []config.VirtualItem{{Source: "camera", Filter: "privacy", DurationMS: 1200, FadeInMS: 400, FadeOutMS: 400}},
		EndAction: "stop", Width: 80, Height: 48, FPS: 10, BitrateKbps: 210, Audio: "g711a",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	old, current, raw := media.NewFanout(48), media.NewFanout(48), media.NewFanout(48)
	for _, camera := range []*media.Fanout{old, current} {
		camera.SetAudioFormat(media.CodecG711U, 8000, 1)
		defer sendCamera(ctx, camera, units, 10, media.CodecG711U)()
	}
	source.SetInputs(map[string]*media.Fanout{"camera/privacy": old, "camera": raw})
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures, audio bytes.Buffer
	var last time.Time
	var gap time.Duration
	var audioEnd int64
	var video int
	for video < len(fadeLuma) || audioEnd < 108000 {
		f := nextLiveFrame(t, ctx, sub)
		u := *f.Unit
		f.Release()
		if raw.Active() || u.Placeholder {
			t.Fatal("replacement left the protected branch")
		}
		if u.IsAudio() {
			if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k < audioEnd || u.PTS90k >= 108000 {
				t.Fatalf("PCMA at %d after %d, size %d", u.PTS90k, audioEnd, len(u.Payload))
			}
			audioEnd = u.PTS90k + 1800
			// The flush can discard up to one picture's trailing audio. Sample
			// the new encoder well beyond that boundary, still in the fade-in.
			if u.PTS90k == 18*1800 || u.PTS90k == 30*1800 || u.PTS90k == 59*1800 {
				audio.Write(u.Payload)
			}
			continue
		}
		if u.PTS90k != int64(video)*9000 || u.DTS90k != u.PTS90k || (video == 0 || video == 3) && !u.DecodableKeyframe() {
			t.Fatalf("picture %d at pts=%d dts=%d idr=%v", video, u.PTS90k, u.DTS90k, u.DecodableKeyframe())
		}
		if !last.IsZero() {
			gap = max(gap, u.Received.Sub(last))
		}
		last = u.Received
		pictures.Write(u.AnnexB())
		video++
		if video == 3 {
			source.SetInputs(map[string]*media.Fanout{"camera/privacy": current, "camera": raw})
		}
	}
	waitForProgramEnd(t, source)
	stop()
	waitForLiveCleanup(t, source, scratch)
	if source.Starts() != 2 || old.Active() || current.Active() || gap > 750*time.Millisecond || source.Snapshot().Retries != 0 {
		t.Fatalf("replacement failed or leaked: starts=%d active=%v/%v gap=%s retries=%d", source.Starts(), old.Active(), current.Active(), gap, source.Snapshot().Retries)
	}
	decoded := decodeProgram(t, ff, &pictures, 80, 48, video)
	for i, want := range fadeLuma {
		if got := int(decoded[i][24*80+40]); max(got-want, want-got) > 3 {
			t.Errorf("picture %d luma = %d, want %d", i, got, want)
		}
	}
	pcm := liveCommand(t, ff, &audio, "-v", "error", "-f", "alaw", "-ar", "8000", "-ac", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	if len(pcm) != 3*320 {
		t.Fatalf("missing audio samples: %d bytes", len(pcm))
	}
	during, _ := pcmStats(pcm[:320])
	full, _ := pcmStats(pcm[320:640])
	end, _ := pcmStats(pcm[640:])
	if full < 100 || during/full < 0.85 || during/full > 0.99 || end > full*0.08 {
		t.Fatalf("incorrect audio fade at replacement: %.1f %.1f %.1f", during, full, end)
	}
	t.Logf("%d decoded pictures, max gap %s, post-replacement audio level %.2f", video, gap, during/full)
}

func TestProgramFadesSeekPauseAndHold(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	fadeFixtures(t, ff, directory)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist:  []config.VirtualItem{{File: "white.mp4", DurationMS: 1200, FadeInMS: 400, FadeOutMS: 400}},
		EndAction: "hold", Width: 80, Height: 48, FPS: 10, BitrateKbps: 210, Audio: "g711u",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var stream bytes.Buffer
	var expected []int
	var last time.Time
	var maxGap time.Duration
	var quiet int
	var lastPTS, audioEnd int64 = -1, -1
	take := func(index, count int, paused bool) {
		t.Helper()
		for i := 0; i < count; {
			f := nextLiveFrame(t, ctx, sub)
			u := *f.Unit
			f.Release()
			if u.IsAudio() {
				if u.Codec != media.CodecG711U || len(u.Payload) != 160 || u.PTS90k < audioEnd {
					t.Fatalf("PCMU packet at %d after %d, size %d", u.PTS90k, audioEnd, len(u.Payload))
				}
				audioEnd = u.PTS90k + 1800
				if i > 0 && (paused || index+i > len(fadeLuma)) {
					if !allBytesEqual(u.Payload) || u.Payload[0] != 0xff {
						t.Fatalf("non-silent audio during hold after %d pictures", i)
					}
					quiet++
				}
				continue
			}
			if i == 0 && !u.Discontinuity {
				continue
			}
			if i == 0 && !u.DecodableKeyframe() || u.Discontinuity != (i == 0) || u.PTS90k <= lastPTS || u.DTS90k != u.PTS90k {
				t.Fatalf("position %d: PTS=%d after %d, boundary=%v, keyframe=%v", i, u.PTS90k, lastPTS, u.Discontinuity, u.DecodableKeyframe())
			}
			if !last.IsZero() {
				maxGap = max(maxGap, u.Received.Sub(last))
			}
			last, lastPTS = u.Received, u.PTS90k
			stream.Write(u.AnnexB())
			j := index
			if !paused {
				j += i
			}
			expected = append(expected, fadeLuma[min(j, len(fadeLuma)-1)])
			i++
		}
	}
	command := func(c ProgramCommand) int {
		t.Helper()
		status, err := source.Command(c)
		if err != nil || !status.Pending {
			t.Fatalf("%s: %+v, %v", c.Action, status, err)
		}
		return int(status.PositionMS / 100)
	}
	take(0, 2, false)
	command(ProgramCommand{Action: "seek", PositionMS: new(int64(200))})
	take(2, 2, false)
	frozen := command(ProgramCommand{Action: "pause"})
	take(frozen, 3, true)
	if source.PID() != 0 || source.Snapshot().VirtualProgram.Pending {
		t.Fatal("pause did not release the encoder or acknowledge the command")
	}
	command(ProgramCommand{Action: "resume"})
	take(frozen, 3, false)
	command(ProgramCommand{Action: "seek", PositionMS: new(int64(900))})
	take(9, 9, false)
	status := source.Snapshot().VirtualProgram
	if files, err := os.ReadDir(scratch); err != nil || len(files) > 0 || status.EncoderPID != 0 || status.PositionMS != 1200 || status.EncoderStarts != 5 || quiet < 30 || maxGap > 800*time.Millisecond {
		t.Fatalf("hold left %d files (%v), status %+v, quiet=%d, gap=%v", len(files), err, status, quiet, maxGap)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	decoded := decodeProgram(t, ff, &stream, 80, 48, len(expected))
	for i, want := range expected {
		if got := int(decoded[i][24*80+40]); max(got-want, want-got) > 3 {
			t.Errorf("picture %d luma = %d, want %d", i, got, want)
		}
	}
	t.Logf("%d decoded, %d silent PCMU packets in holds, max gap %s", len(expected), quiet, maxGap)
}

func TestProgramFadesVeryShortClips(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	fadeFixtures(t, ff, directory)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{
			{File: "white.png", DurationMS: 100, FadeInMS: 5000, FadeOutMS: 5000},
			{File: "white.png", DurationMS: 200, FadeInMS: 5000, FadeOutMS: 5000},
			{File: "white.mp4", DurationMS: 300, FadeInMS: 5000, FadeOutMS: 1},
			{File: "white.png", DurationMS: 300, FadeInMS: 1, FadeOutMS: 5000},
		},
		EndAction: "hold", Width: 80, Height: 48, FPS: 10, BitrateKbps: 210,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var stream bytes.Buffer
	want := []int{235, 235, 235, 16, 235, 16, 16, 235, 16, 16, 16, 16}
	for i := range want {
		u := nextProgramVideo(t, ctx, sub)
		if u.PTS90k != int64(i)*9000 || u.Discontinuity != (i == 0) {
			t.Fatalf("picture %d: PTS=%d, boundary=%v", i, u.PTS90k, u.Discontinuity)
		}
		stream.Write(u.AnnexB())
	}
	if source.PID() != 0 || source.Starts() != 4 || source.Snapshot().VirtualProgram.PositionMS != 900 {
		t.Fatalf("invalid final held image: %+v", source.Snapshot().VirtualProgram)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	decoded := decodeProgram(t, ff, &stream, 80, 48, len(want))
	for i, expected := range want {
		if got := int(decoded[i][24*80+40]); max(got-expected, expected-got) > 3 {
			t.Errorf("picture %d luma = %d, want %d", i, got, expected)
		}
	}
}

func BenchmarkProgramG711Fade(b *testing.B) {
	transition := transition{length: 2 * time.Second, enter: 300 * time.Millisecond, leave: 300 * time.Millisecond}
	for _, codec := range []media.Codec{media.CodecG711A, media.CodecG711U} {
		for _, test := range []struct {
			phase string
			pts   int64
		}{{"in", 9000}, {"steady", 90000}, {"out", 171000}} {
			b.Run(string(codec)+"/"+test.phase, func(b *testing.B) {
				data := bytes.Repeat([]byte{0x29}, liveAudioPacket)
				var packet [liveAudioPacket]byte
				b.ReportAllocs()
				for b.Loop() {
					copy(packet[:], data)
					if err := transition.scaleG711(packet[:], codec, test.pts); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
