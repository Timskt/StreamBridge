//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestProgramRateHistoryUsesRollingWindow(t *testing.T) {
	start := time.Now()
	limit := config.VirtualRateLimit{Starts: 100, WindowSeconds: 16}
	var history startHistory
	if !history.blockedUntil(limit, start).IsZero() || history.used(limit, start) != 0 {
		t.Fatal("empty history used a quota")
	}
	for n := range 100 {
		history.record(limit, start.Add(time.Duration(n)*time.Millisecond))
	}
	release := start.Add(16 * time.Second)
	if got := history.blockedUntil(limit, release.Add(-time.Nanosecond)); !got.Equal(release) {
		t.Fatalf("next release = %v, want %v", got, release)
	}
	if got := history.blockedUntil(limit, release); !got.IsZero() || history.used(limit, release) != 99 {
		t.Fatal("the oldest start must expire at the exact window boundary")
	}
	history.record(limit, release)
	if got := history.blockedUntil(limit, release); !got.Equal(release.Add(time.Millisecond)) || len(history.starts) != 100 {
		t.Fatalf("ring did not replace its oldest entry: next %v, length %d", got, len(history.starts))
	}
}

func TestProgramRateCommitAfterPacingBeforePublication(t *testing.T) {
	spec := config.VirtualSource{Playlist: []config.VirtualItem{{File: "red.png", DurationMS: 5000,
		RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 10}}}}
	output := media.NewFanout(4)
	source := New(config.Source{VirtualSource: &spec}, 1, output, nil)
	item := programItem{item: source.spec.Playlist[0], length: 5 * time.Second}
	source.setProgram(program{items: []programItem{item}, limited: true, cycle: item.length})
	part := encodingPart{item: item.item, occurrence: programOccurrence{index: 1}}
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe to shared program")
	}
	defer sub.Stop()
	unit := media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{0x67}, {0x68}, {0x65}}}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	clock := liveClock{source: source, fps: 10}
	if err := clock.accept(canceled, unit, &part); err != context.Canceled {
		t.Fatalf("canceled before pacing: %v", err)
	}
	if _, err := source.Command(ProgramCommand{Action: "restart"}); err != nil {
		t.Fatal(err)
	}
	clock = liveClock{source: source, fps: 10}
	if err := clock.accept(t.Context(), unit, &part); err != errProgramSuperseded {
		t.Fatalf("superseded command published a picture: %v", err)
	}
	if len(sub.C) != 0 || source.Snapshot().VirtualProgram.RateLimits[0].Starts != 0 {
		t.Fatal("unpublished picture consumed quota")
	}
	request := source.beginPlayback()
	part.revision, part.occurrence.epoch = request.revision, request.epoch
	clock = liveClock{source: source, fps: 10}
	if err := clock.accept(t.Context(), unit, &part); err != nil {
		t.Fatal(err)
	}
	if len(sub.C) != 1 {
		t.Fatal("first accepted picture did not reach subscriber")
	}
	// The caller has not updated the cursor or acknowledged playback yet.
	if _, err := source.Command(ProgramCommand{Action: "restart"}); err != ErrProgramCommand {
		t.Fatalf("a command arriving at the first picture reused its quota: %v", err)
	}
}

func TestProgramRatePauseInsertionAndSharedIdle(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, false)
	writeProgramRatePicture(t, filepath.Join(directory, "red.png"), color.RGBA{R: 255, A: 255})
	writeProgramRatePicture(t, filepath.Join(directory, "blue.png"), color.RGBA{B: 255, A: 255})
	writeProgramRatePicture(t, filepath.Join(directory, "white.png"), color.White)
	limit := &config.VirtualRateLimit{Starts: 1, WindowSeconds: 30}
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{{File: "red.png", DurationMS: 10000, RateLimit: limit},
			{File: "blue.png", DurationMS: 400, RateLimit: limit}},
		BackupFile: "white.png", Clock: "shared", Width: 80, Height: 48, FPS: 10, BitrateKbps: 200,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe to shared program")
	}
	defer sub.Stop()
	var stream bytes.Buffer
	var levels []int
	lastPTS := int64(-1)
	var previous time.Time
	var gap time.Duration
	take := func(boundary bool, luma, count int) {
		t.Helper()
		for i := 0; i < count; {
			u := nextProgramVideo(t, ctx, sub)
			if i == 0 && boundary && !u.Discontinuity {
				continue
			}
			if i == 0 && !u.DecodableKeyframe() || u.PTS90k <= lastPTS {
				t.Fatalf("invalid handoff: IDR %t, PTS %d after %d", u.DecodableKeyframe(), u.PTS90k, lastPTS)
			}
			if !previous.IsZero() {
				gap = max(gap, u.Received.Sub(previous))
			}
			previous, lastPTS = u.Received, u.PTS90k
			stream.Write(u.AnnexB())
			levels = append(levels, luma)
			i++
		}
	}
	command := func(action string, index int) {
		t.Helper()
		if _, err := source.Command(ProgramCommand{Action: action, ItemIndex: index}); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	take(true, 81, 2)
	command("pause", 0)
	take(true, 81, 2)
	command("insert", 2)
	take(true, 41, 4)
	take(false, 81, 2)
	status := source.Snapshot().VirtualProgram
	if !status.Paused || status.Inserting || status.ItemIndex != 1 || *status.EligibleItems != 0 ||
		len(status.RateLimits) != 2 || status.RateLimits[0].Starts != 1 || status.RateLimits[1].Starts != 1 {
		t.Fatalf("failed to resume the admitted occurrence: %+v", status)
	}
	command("resume", 0)
	take(true, 81, 3)
	sub.Stop()
	waitForLiveCleanup(t, source, scratch)
	previous = time.Time{}
	sub, ok = output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("resubscribe to shared program")
	}
	defer sub.Stop()
	take(true, 235, 2)
	status = source.Snapshot().VirtualProgram
	if !status.AutoBackup || *status.EligibleItems != 0 || source.Snapshot().Retries != 0 || gap > time.Second {
		t.Fatalf("shared idle reset quotas or retained a previous occurrence: %+v, gap %s", status, gap)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	decoded := decodeProgram(t, ff, &stream, 80, 48, len(levels))
	for i, want := range levels {
		if delta := int(decoded[i][0]) - want; delta < -2 || delta > 2 {
			t.Errorf("picture %d Y=%d, want %d", i, decoded[i][0], want)
		}
	}
	t.Logf("%d decoded frames with quota, pause, insert, resume and idle return, longest active gap %s", len(decoded), gap)
}

func TestProgramRateFailedRepeatReleasesOccurrence(t *testing.T) {
	_, directory, _ := liveTestEnvironment(t, false)
	file := filepath.Join(directory, "red.png")
	writeProgramRatePicture(t, file, color.RGBA{R: 255, A: 255})
	spec := config.VirtualSource{Playlist: []config.VirtualItem{{File: "red.png", DurationMS: 600, Repeat: 2,
		RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 30}}}, Width: 80, Height: 48, FPS: 10, BitrateKbps: 200}
	output := media.NewFanout(16)
	source := New(config.Source{VirtualSource: &spec}, 1, output, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe to shared program")
	}
	defer sub.Stop()
	done := make(chan error, 1)
	go func() { done <- source.runOnce(ctx, &playbackRequest{}) }()
	nextProgramVideo(t, ctx, sub)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || ctx.Err() != nil {
		t.Fatalf("missing next repeat should fail, got %v", err)
	}
	if source.frames.Load() != 6 || source.control.rate.current.index != 0 || source.Snapshot().VirtualProgram.RateLimits[0].Starts != 1 {
		t.Fatal("failed repeat retained a free admission or reset its charged start")
	}
	writeProgramRatePicture(t, file, color.RGBA{R: 255, A: 255})
	if err := source.runOnce(ctx, &playbackRequest{}); err == nil {
		t.Fatal("repaired file unexpectedly restarted")
	} else if _, waiting := err.(*programWait); !waiting || source.frames.Load() != 7 || !source.programBlanked {
		t.Fatalf("repaired item should be waiting on black, got %v", err)
	}
}

func TestProgramRateStopDoesNotRestartWhenQuotaReturns(t *testing.T) {
	_, directory, scratch := liveTestEnvironment(t, false)
	writeProgramRatePicture(t, filepath.Join(directory, "red.png"), color.RGBA{R: 255, A: 255})
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist:  []config.VirtualItem{{File: "red.png", DurationMS: 300, RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 1}}},
		EndAction: "stop", Width: 80, Height: 48, FPS: 10, BitrateKbps: 200,
	})
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe to finite program")
	}
	defer sub.Stop()
	waitForProgramEnd(t, source)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Stopping a restricted program flushes its output and sends one black
	// keyframe. Consume that before checking for the first replacement IDR.
	blank := nextProgramVideo(t, ctx, sub)
	if !blank.Random || len(sub.C) != 0 {
		t.Fatal("stopping left earlier pictures in the delivery queue")
	}
	if _, err := source.Command(ProgramCommand{Action: "restart"}); err != ErrProgramCommand {
		t.Fatalf("early restart reused quota: %v", err)
	}
	time.Sleep(time.Until(source.lastFrame.Load().Add(time.Second)))
	snap := source.Snapshot()
	if snap.State != "ended" || snap.VideoFrames != 4 || *snap.VirtualProgram.EligibleItems != 1 || snap.VirtualProgram.RateLimits[0].Starts != 0 {
		t.Fatalf("finite program restarted at renewal: %+v", snap)
	}
	if _, err := source.Command(ProgramCommand{Action: "restart"}); err != nil {
		t.Fatalf("restart rejected after renewal: %v", err)
	}
	first := nextProgramVideo(t, ctx, sub)
	if !first.Random || first.PTS90k <= blank.PTS90k || bytes.Equal(first.AnnexB(), blank.AnnexB()) {
		t.Fatal("restart did not emit a fresh keyframe after the stopping picture")
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
}

func TestProgramRateRepeatsThenFallbackAndRestarts(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, false)
	writeProgramRatePicture(t, filepath.Join(directory, "red.png"), color.RGBA{R: 255, A: 255})
	writeProgramRatePicture(t, filepath.Join(directory, "blue.png"), color.RGBA{B: 255, A: 255})
	baseline := len(workers)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{{File: "red.png", DurationMS: 300, Repeat: 2, Weight: 2,
			RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 3}}},
		Order: "weighted", BackupFile: "blue.png", Width: 80, Height: 48, FPS: 10, BitrateKbps: 200, Audio: "g711a",
	})
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe to shared program")
	}
	defer sub.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var stream bytes.Buffer
	var lastPTS, audioEnd int64 = -1, -1
	var used, recovered, backups int
	for {
		frame := nextLiveFrame(t, ctx, sub)
		unit := *frame.Unit
		if !unit.IsVideo() {
			if unit.PTS90k < audioEnd || len(unit.Payload) != 160 || !allBytesEqual(unit.Payload) {
				t.Fatalf("non-contiguous output audio at %d (end %d)", unit.PTS90k, audioEnd)
			}
			audioEnd = unit.PTS90k + 1800
			frame.Release()
			continue
		}
		if unit.PTS90k <= lastPTS {
			t.Fatalf("video timestamp decreased: %d after %d", unit.PTS90k, lastPTS)
		}
		lastPTS = unit.PTS90k
		stream.Write(unit.AnnexB())
		frame.Release()
		used++
		if used == 4 {
			program := source.Snapshot().VirtualProgram
			if len(program.RateLimits) != 1 || program.RateLimits[0].Starts != 1 || program.RateLimits[0].NextAvailableAt == "" || program.ItemIndex != 1 {
				t.Fatalf("consecutive repeat changed the admission state: %+v", program)
			}
			for _, action := range []string{"jump", "insert"} {
				if _, err := source.Command(ProgramCommand{Action: action, ItemIndex: 1}); err != ErrProgramCommand {
					t.Fatalf("%s bypassed quota: %v", action, err)
				}
			}
			if _, err := source.Command(ProgramCommand{Action: "backup", BackupFile: "red.png"}); err != ErrProgramCommand {
				t.Fatalf("limited program became a manual still: %v", err)
			}
		}
		if source.Snapshot().VirtualProgram.AutoBackup {
			backups++
			if backups == 2 && source.PID() != 0 {
				t.Fatal("stable backup kept a child process")
			}
		} else if backups > 0 {
			recovered++
			if recovered == 1 && (!unit.Random || len(unit.NALUs) < 3 || unit.NALUs[0][0]&31 != 7 || unit.NALUs[1][0]&31 != 8) {
				t.Fatal("resumed program did not begin at a self-contained keyframe")
			}
			if recovered == 2 {
				break
			}
		}
	}
	pictures := decodeProgram(t, ff, &stream, 80, 48, used)
	if len(pictures) != 6+backups+recovered || backups < 10 {
		t.Fatalf("frames = %d, expected six main, >=10 backup, and two recovered (backup %d, recovered %d)", len(pictures), backups, recovered)
	}
	for i, pixels := range pictures {
		expected := 81
		if i >= 6 && i < 6+backups {
			expected = 41
		}
		if delta := int(pixels[0]) - expected; delta < -2 || delta > 2 {
			t.Fatalf("frame %d Y=%d, want %d", i, pixels[0], expected)
		}
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	if len(workers) != baseline {
		t.Fatal("program leaked a worker slot")
	}
}

func writeProgramRatePicture(t *testing.T, path string, shade color.Color) {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 80, 48))
	for y := range 48 {
		for x := range 80 {
			picture.Set(x, y, shade)
		}
	}
	var content bytes.Buffer
	if err := png.Encode(&content, picture); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}
