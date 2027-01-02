//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestProgramEffectsChangePixelsAndAudioOnOneTimeline(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	original := liveVideoFixture(t, ff, directory)
	const sourceWidth, sourceHeight = 160, 96
	crop := &config.VirtualCrop{X: 31, Y: 11, Width: 80, Height: 48}
	width, height := crop.Width, crop.Height
	spec := config.VirtualSource{
		Width: height, Height: width, FPS: 10, BitrateKbps: 500, Audio: "g711a", EndAction: "stop",
		Playlist: []config.VirtualItem{
			{File: "live.mp4", DurationMS: 100, Crop: &config.VirtualCrop{X: 101, Y: 19, Width: 60, Height: 32}},
			{File: "live.mp4", StartMS: 200, DurationMS: 400, SpeedPct: 50, VolumePct: new(50), Crop: crop, Rotate: 90, Mirror: "horizontal"},
			{File: "live.mp4", StartMS: 200, DurationMS: 400, SpeedPct: 200, VolumePct: new(0), Crop: crop, Rotate: 90, Mirror: "horizontal"},
		},
	}
	source, output, stop := startLiveTestSource(t, spec)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures, pcma bytes.Buffer
	var video, sound int
	var last time.Time
	var maxGap time.Duration
	for video < 10 || sound < 50 {
		frame := nextLiveFrame(t, ctx, sub)
		unit := frame.Unit
		if unit.IsVideo() {
			if unit.PTS90k != int64(video)*9000 || unit.DTS90k != unit.PTS90k || unit.Discontinuity != (video == 0) || (video == 0 || video == 8) && !unit.Random {
				t.Fatalf("video #%d PTS/DTS=%d/%d, random=%t, boundary=%t", video, unit.PTS90k, unit.DTS90k, unit.Random, unit.Discontinuity)
			}
			if !last.IsZero() {
				maxGap = max(maxGap, unit.Received.Sub(last))
			}
			last = unit.Received
			pictures.Write(unit.AnnexB())
			video++
		} else {
			if unit.Codec != media.CodecG711A || unit.PTS90k != int64(sound)*1800 || len(unit.Payload) != 160 {
				t.Fatalf("audio #%d PTS=%d, bytes=%d", sound, unit.PTS90k, len(unit.Payload))
			}
			pcma.Write(unit.Payload)
			sound++
		}
		frame.Release()
	}
	waitForProgramEnd(t, source)
	if source.Starts() != 2 || source.Snapshot().Retries != 0 || source.Snapshot().VirtualProgram.SkippedItems != 1 || maxGap > 500*time.Millisecond {
		t.Fatalf("playlist stalled or retried: gap %s, starts %d, %+v", maxGap, source.Starts(), source.Snapshot())
	}
	decoded := decodeProgram(t, ff, &pictures, height, width, 10)
	step := sourceWidth * sourceHeight * 3 / 2
	// Clockwise rotation followed by horizontal mirror transposes the luma.
	// Compare against exact source positions instead of a transformed reference encode.
	for i, wantFrame := range []int{2, 2, 3, 3, 4, 4, 5, 5, 2, 4} {
		pixel := make([]byte, width*height)
		input := original[wantFrame*step : wantFrame*step+sourceWidth*sourceHeight]
		for y := range width {
			for x := range height {
				pixel[y*height+x] = input[(x+crop.Y)*sourceWidth+y+crop.X]
			}
		}
		if distance := pixelDistance(decoded[i], pixel); distance > 2 {
			t.Fatalf("picture %d differs from transformed source frame %d by %.2f", i, wantFrame, distance)
		}
	}
	quiet := pcma.Bytes()[40*160:]
	if !allBytesEqual(quiet) {
		t.Fatal("muted clip contained a non-silent PCM sample")
	}
	// Read decoded audio samples from both the resized PCMA tone and its
	// original AAC. Keep the comparison away from seek and EOF padding.
	pcm := liveCommand(t, ff, &pcma, "-v", "error", "-f", "alaw", "-ar", "8000", "-ac", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	want := liveCommand(t, ff, nil, "-v", "error", "-ss", "0.2", "-i", filepath.Join(directory, "live.mp4"), "-t", "0.3", "-vn", "-ar", "8000", "-ac", "1", "-f", "s16le", "pipe:1")
	level, crossings := pcmStats(pcm[1600:6400])
	wantLevel, wantCrossings := pcmStats(want)
	if ratio := level / wantLevel; ratio < 0.45 || ratio > 0.55 || crossings < wantCrossings-3 || crossings > wantCrossings+3 {
		t.Fatalf("tempo changed pitch or gain: got level %.1f %d crossings, baseline %.1f %d crossings", level, crossings, wantLevel, wantCrossings)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	t.Logf("%d decoded cropped, rotated and mirrored pictures, %d PCMA packets, maximum interval %s, %.2f× tone level at original pitch", video, sound, maxGap, level/wantLevel)
}

func TestProgramCropOnRotatedVideo(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	original := liveVideoFixture(t, ff, directory)
	input, portrait := filepath.Join(directory, "live.mp4"), filepath.Join(directory, "portrait.mp4")
	args := []string{"-v", "error", "-i", input, "-map", "0:v:0", "-c:v", "copy", "-metadata:s:v:0", "rotate=90", portrait}
	if bytes.Contains(liveCommand(t, ff, nil, "-hide_banner", "-h", "full"), []byte("-display_rotation")) {
		args = []string{"-v", "error", "-display_rotation", "90", "-i", input, "-map", "0:v:0", "-c:v", "copy", portrait}
	}
	liveCommand(t, ff, nil, args...)
	crop := &config.VirtualCrop{X: 31, Y: 105, Width: 48, Height: 44}
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Width: crop.Width, Height: crop.Height, FPS: 10, EndAction: "stop",
		Playlist: []config.VirtualItem{{File: "portrait.mp4", DurationMS: 300, Crop: crop}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures bytes.Buffer
	for range 3 {
		u := nextProgramVideo(t, ctx, sub)
		pictures.Write(u.AnnexB())
	}
	waitForProgramEnd(t, source)
	for i, luma := range decodeProgram(t, ff, &pictures, crop.Width, crop.Height, 3) {
		input := original[i*160*96*3/2:]
		want := make([]byte, crop.Width*crop.Height)
		for y := range crop.Height {
			for x := range crop.Width {
				want[y*crop.Width+x] = input[(crop.X+x)*160+159-(crop.Y+y)]
			}
		}
		if distance := pixelDistance(luma, want); distance > 2 {
			t.Fatalf("frame %d differs from display-oriented crop by %.2f", i, distance)
		}
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
}

func TestProgramCropOnEXIFStillReusesClosedGOP(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, false)
	still := image.NewGray(image.Rect(0, 0, 96, 48))
	for y := range 48 {
		for x := 52; x < 96; x++ {
			still.SetGray(x, y, color.Gray{Y: 220})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, still, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	// EXIF orientation 6 requests a 90° rotation. This program explicitly
	// crops the stored pixel order, including on FFmpeg releases that auto-rotate.
	const exif = "\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
	jpegWithEXIF := append([]byte("\xff\xd8"+exif), encoded.Bytes()[2:]...)
	if err := os.WriteFile(filepath.Join(directory, "portrait.jpg"), jpegWithEXIF, 0600); err != nil {
		t.Fatal(err)
	}
	crop := &config.VirtualCrop{X: 55, Y: 11, Width: 40, Height: 24}
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Width: crop.Width, Height: crop.Height, FPS: 4, EndAction: "stop",
		Playlist: []config.VirtualItem{{File: "portrait.jpg", DurationMS: 1500, Crop: crop}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures bytes.Buffer
	for i := range 6 {
		u := nextProgramVideo(t, ctx, sub)
		if u.PTS90k != int64(i)*22500 || (i == 0 || i == 4) && !u.Random || source.PID() != 0 {
			t.Fatalf("frame %d PTS=%d IDR=%t PID=%d", i, u.PTS90k, u.Random, source.PID())
		}
		pictures.Write(u.AnnexB())
	}
	waitForProgramEnd(t, source)
	if source.Starts() != 1 || source.Snapshot().Retries != 0 {
		t.Fatalf("cropped still did not reuse one closed GOP: %+v", source.Snapshot())
	}
	for i, luma := range decodeProgram(t, ff, &pictures, crop.Width, crop.Height, 6) {
		for _, value := range luma {
			if value < 190 {
				t.Fatalf("stored-pixel crop exposed an unexpected area in frame %d, value %d", i, value)
			}
		}
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
}

func pcmStats(samples []byte) (level float64, zeroCrossings int) {
	var last int16
	for i := 0; i+1 < len(samples); i += 2 {
		value := int16(uint16(samples[i]) | uint16(samples[i+1])<<8)
		if i != 0 && (last < 0) != (value < 0) {
			zeroCrossings++
		}
		last = value
		level += float64(max(int(value), -int(value)))
	}
	return level / float64(len(samples)/2), zeroCrossings
}

func TestProgramSpeedResumesBetweenInputFrames(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	original := liveVideoFixture(t, ff, directory)
	for _, file := range []string{"live.mp4", "live.mkv", "live.ts"} {
		t.Run(file, func(t *testing.T) {
			if file != "live.mp4" {
				// Preserve the original frame grid. Older Matroska muxers
				// otherwise shift some pictures by the AAC encoder delay.
				liveCommand(t, ff, nil, "-v", "error", "-i", filepath.Join(directory, "live.mp4"), "-c", "copy",
					"-avoid_negative_ts", "disabled", filepath.Join(directory, file))
			}
			spec := config.VirtualSource{
				Width: 160, Height: 96, FPS: 10, BitrateKbps: 500, Clock: "resume", Audio: "g711a", EndAction: "stop",
				Playlist: []config.VirtualItem{{File: file, StartMS: 200, DurationMS: 1000, SpeedPct: 50}},
			}
			source, output, stop := startLiveTestSource(t, spec)
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			var pictures bytes.Buffer
			var count int
			// Resume at 350 ms, then at 1150 ms. Both instants land between
			// input frames. The latter is past the last presentation timestamp.
			for round, n := range []int{3, 16, 1} {
				sub, ok := output.SubscribeUnits(ctx)
				if !ok {
					t.Fatal("subscribe")
				}
				for i := range n {
					u := nextProgramVideo(t, ctx, sub)
					if u.PTS90k != int64(count)*9000 || i == 0 && (!u.Random || !u.Discontinuity) {
						t.Fatalf("round %d, frame %d, PTS %d, boundary=%t", round, i, u.PTS90k, u.Discontinuity)
					}
					pictures.Write(u.AnnexB())
					count++
				}
				if count == 20 {
					waitForProgramEnd(t, source)
				}
				sub.Stop()
				waitForLiveCleanup(t, source, scratch)
			}
			stop()
			if source.Starts() != 3 || source.Snapshot().Retries != 0 {
				t.Fatalf("resume retried: %+v", source.Snapshot())
			}
			for i, luma := range decodeProgram(t, ff, &pictures, 160, 96, count) {
				input := 2 + i/2
				offset := input * 160 * 96 * 3 / 2
				if distance := pixelDistance(luma, original[offset:offset+160*96]); distance > 2 {
					t.Fatalf("picture %d differs from source frame %d by %.2f", i, input, distance)
				}
			}
			t.Logf("%d decoded half-speed samples across 3 subscriptions including last half-frame", count)
		})
	}
}

func TestProgramShuffleKeepsRoundOnResumeAndJump(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	const width, height = 80, 48
	colors := []struct {
		color            string
		minLuma, maxLuma byte
	}{{"red", 70, 95}, {"blue", 35, 50}, {"yellow", 185, 220}}
	spec := config.VirtualSource{Order: "shuffle", Seed: 777, Clock: "resume", Width: width, Height: height, FPS: 10, BitrateKbps: 200}
	for i, color := range colors {
		name := fmt.Sprintf("%d.png", i)
		liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c="+color.color+":s=80x48", "-frames:v", "1", "-threads", "1", filepath.Join(directory, name))
		spec.Playlist = append(spec.Playlist, config.VirtualItem{File: name, DurationMS: 200})
	}
	order := program{cycle: 600 * time.Millisecond, order: &playlistOrder{round: -1, seed: uint64(spec.Seed)}}
	for i, item := range spec.Playlist {
		item.Repeat = 1
		order.items = append(order.items, programItem{item: item, index: i, length: 200 * time.Millisecond})
	}
	source, output, stop := startLiveTestSource(t, spec)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var pictures bytes.Buffer
	var items []int
	var lastPTS int64 = -1
	capture := func(sub media.Subscriber, at time.Duration, count int, boundary bool) {
		t.Helper()
		for i := range count {
			u := nextProgramVideo(t, ctx, sub)
			for boundary && i == 0 && !u.Discontinuity {
				u = nextProgramVideo(t, ctx, sub)
			}
			if u.PTS90k <= lastPTS || i == 0 && boundary && !u.Random {
				t.Fatalf("non-increasing PTS or missing IDR at picture %d", i)
			}
			lastPTS = u.PTS90k
			p, phase := order.atRound(at+time.Duration(i)*100*time.Millisecond, true)
			items = append(items, p.position(phase).item.index)
			pictures.Write(u.AnnexB())
		}
	}
	first, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer first.Stop()
	capture(first, 0, 9, true)
	first.Stop()
	waitForLiveCleanup(t, source, scratch)
	second, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe after idle")
	}
	defer second.Stop()
	capture(second, 900*time.Millisecond, 2, true)
	at := 1000 * time.Millisecond
	for _, command := range []ProgramCommand{{Action: "next"}, {Action: "previous"}, {Action: "jump", ItemIndex: 3}, {Action: "jump", ItemIndex: 3}} {
		var ok bool
		at, ok = order.destination(command, at, true, availability{})
		if !ok {
			t.Fatal("invalid test destination")
		}
		status, err := source.Command(command)
		p, phase := order.atRound(at, true)
		if err != nil || status.PositionMS != phase.Milliseconds() || status.ItemIndex != p.position(phase).item.index+1 {
			t.Fatalf("command %+v: got %+v, %v", command, status, err)
		}
		capture(second, at, 1, true)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	decoded := decodeProgram(t, ff, &pictures, width, height, len(items))
	for i, luma := range decoded {
		color := colors[items[i]]
		if luma[0] < color.minLuma || luma[0] > color.maxLuma {
			t.Fatalf("incorrect item at picture %d: luma=%d wanted %s", i, luma[0], color.color)
		}
	}
	t.Logf("%d decoded pictures across a shuffled loop, idle resume and four explicit jumps", len(decoded))
}
