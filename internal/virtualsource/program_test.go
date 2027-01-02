//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestPlaylistKeepsTimestampAndHonorsEndAction(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	for _, item := range []struct{ name, color string }{{"red.mp4", "red"}, {"blue.mp4", "blue"}, {"unused.mp4", "green"}} {
		liveCommand(t, ff, nil, "-loglevel", "error", "-f", "lavfi", "-i",
			"color=c="+item.color+":size=80x48:rate=10:duration=0.6", "-c:v", "libx264", "-threads", "1", "-g", "10", "-bf", "0", "-an", filepath.Join(directory, item.name))
	}
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{
			{File: "red.mp4", DurationMS: 600},
			{File: "unused.mp4", DurationMS: 600, Disabled: true},
			{File: "blue.mp4", DurationMS: 600},
		},
		EndAction: "stop", Width: 80, Height: 48, FPS: 10, BitrateKbps: 200, Audio: "g711a",
	})
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var pictures bytes.Buffer
	var video []media.AccessUnit
	var audio int
	for len(video) < 12 || audio < 60 {
		frame := nextLiveFrame(t, ctx, sub)
		u := *frame.Unit
		frame.Release()
		if u.IsVideo() {
			pictures.Write(u.AnnexB())
			video = append(video, u)
		} else {
			if u.Codec != media.CodecG711A || u.PTS90k != int64(audio)*1800 || len(u.Payload) != 160 || !allBytesEqual(u.Payload) {
				t.Fatalf("unexpected PCMA packet %d, PTS %d", audio, u.PTS90k)
			}
			audio++
		}
	}
	for i, frame := range video {
		if frame.PTS90k != int64(i)*9000 || frame.Discontinuity != (i == 0) {
			t.Fatalf("timeline discontinuity at frame %d: pts=%d boundary=%v", i, frame.PTS90k, frame.Discontinuity)
		}
	}
	if source.Starts() != 2 || source.Snapshot().VirtualProgram == nil || source.Snapshot().VirtualProgram.SkippedItems != 0 {
		t.Fatalf("disabled item affected play count: %+v", source.Snapshot())
	}
	waitForProgramEnd(t, source)
	if source.PID() != 0 || source.Snapshot().Retries != 0 {
		t.Fatal("encoder survived stop action")
	}
	decoded := decodeProgram(t, ff, &pictures, 80, 48, 12)
	if pixelDistance(decoded[0], decoded[5]) > 1 || pixelDistance(decoded[6], decoded[11]) > 1 || decoded[5][0] < 70 || decoded[6][0] > 50 {
		t.Fatal("disabled or incorrect playlist item reached the output")
	}
	if _, err := source.Command(ProgramCommand{Action: "restart"}); err != nil {
		t.Fatal(err)
	}
	if sample := nextProgramVideo(t, ctx, sub); !sample.Random || sample.PTS90k <= video[11].PTS90k {
		t.Fatal("explicit restart failed after the program ended")
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
}

func TestProgramPauseJumpAndBackupRestore(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=2.5",
		"-c:v", "libx264", "-threads", "1", "-g", "20", "-bf", "2", "-an", filepath.Join(directory, "live.mp4"))
	for _, item := range []struct{ name, color string }{{"blue.png", "blue"}, {"fallback.png", "yellow"}} {
		liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c="+item.color+":s=160x96", "-frames:v", "1", "-threads", "1", filepath.Join(directory, item.name))
	}
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist:   []config.VirtualItem{{File: "live.mp4", Repeat: 2}, {File: "skip.jpg", DurationMS: 250, Disabled: true}, {File: "blue.png", DurationMS: 2000}},
		BackupFile: "fallback.png", EndAction: "loop", Width: 160, Height: 96, FPS: 10, BitrateKbps: 500,
	})
	if _, err := source.Command(ProgramCommand{Action: "next"}); err != ErrProgramUnavailable {
		t.Fatalf("unexpected idle response: %v", err)
	}
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	var pictures bytes.Buffer
	var last time.Time
	var maxGap time.Duration
	var lastPTS int64 = -1
	count := 0
	take := func(n int, boundary bool) int {
		t.Helper()
		start := count
		for i := 0; i < n; {
			video := nextProgramVideo(t, ctx, sub)
			if boundary && i == 0 && !video.Discontinuity {
				continue
			} // a packet already in flight before the command
			if boundary && i == 0 && (!video.Random || len(video.NALUs) < 3 || video.NALUs[0][0]&31 != 7 || video.NALUs[1][0]&31 != 8) {
				t.Fatal("control failed to start with parameter sets and IDR")
			}
			if video.PTS90k <= lastPTS || video.PTS90k != video.DTS90k {
				t.Fatalf("timestamp jumped backwards: %d after %d", video.PTS90k, lastPTS)
			}
			if !last.IsZero() {
				maxGap = max(maxGap, video.Received.Sub(last))
			}
			lastPTS, last = video.PTS90k, video.Received
			pictures.Write(video.AnnexB())
			count++
			i++
		}
		return start
	}
	original := take(4, true)
	for _, bad := range []ProgramCommand{
		{Action: "backup", BackupFile: "../fallback.png"}, {Action: "backup", BackupFile: "not-listed.jpg"}, {Action: "backup", BackupFile: "live.mp4"},
		{Action: "jump", ItemIndex: 2}, {Action: "jump", ItemIndex: 0}, {Action: "restart", ItemIndex: 1}, {Action: "stop"},
	} {
		if _, err := source.Command(bad); err != ErrProgramCommand {
			t.Fatalf("invalid command accepted: %+v, %v", bad, err)
		}
	}
	apply := func(command ProgramCommand, n, index int, paused, backup bool) int {
		t.Helper()
		intent, err := source.Command(command)
		if err != nil || !intent.Pending || intent.Paused != paused || intent.Backup != backup || intent.ItemIndex != index {
			t.Fatalf("command %s: %+v, %v", command.Action, intent, err)
		}
		at := take(n, true)
		actual := source.Snapshot().VirtualProgram
		encoderExpected := !paused && !backup && index != 3
		if actual.Pending || actual.Paused != paused || actual.Backup != backup || actual.ItemIndex != index || actual.CycleMS != 7000 || (actual.EncoderPID != 0) != encoderExpected {
			t.Fatalf("unapplied %s: %+v", command.Action, actual)
		}
		if (backup || paused) && actual.PositionMS != intent.PositionMS {
			t.Fatal("interrupted program clock kept running")
		}
		return at
	}
	paused := apply(ProgramCommand{Action: "pause"}, 4, 1, true, false)
	backup := apply(ProgramCommand{Action: "backup"}, 3, 1, true, true)
	restored := apply(ProgramCommand{Action: "restore"}, 3, 1, true, false)
	resumed := apply(ProgramCommand{Action: "resume"}, 5, 1, false, false)
	jumped := apply(ProgramCommand{Action: "jump", ItemIndex: 3}, 3, 3, false, false)
	prev := apply(ProgramCommand{Action: "previous"}, 3, 1, false, false)
	next := apply(ProgramCommand{Action: "next"}, 3, 3, false, false)
	restarted := apply(ProgramCommand{Action: "restart"}, 3, 1, false, false)
	if source.Starts() != 9 || source.Snapshot().Retries != 0 || maxGap > time.Second {
		t.Fatalf("unexpected restart or output stall: starts=%d retries=%d gap=%s", source.Starts(), source.Snapshot().Retries, maxGap)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	luma := decodeProgram(t, ff, &pictures, 160, 96, count)
	if pixelDistance(luma[original], luma[original+3]) < 2 || pixelDistance(luma[paused], luma[paused+3]) > 1 || pixelDistance(luma[paused], luma[restored]) > 1 ||
		pixelDistance(luma[resumed], luma[resumed+4]) < 2 || pixelDistance(luma[original], luma[prev]) > 1 || pixelDistance(luma[original], luma[restarted]) > 1 {
		t.Fatal("dynamic program, paused picture, or restored position differs from the expected frame")
	}
	if luma[backup][0] < 180 || luma[jumped][0] > 55 || pixelDistance(luma[jumped], luma[next]) > 1 {
		t.Fatal("wrong emergency card or navigation target")
	}
	t.Logf("%d decoded pictures, eight controls, longest transition gap %s", count, maxGap)
}

func decodeProgram(t *testing.T, ff string, pictures *bytes.Buffer, width, height, count int) [][]byte {
	t.Helper()
	return decodeProgramCodec(t, ff, pictures, width, height, count, "h264")
}

func decodeProgramCodec(t *testing.T, ff string, pictures *bytes.Buffer, width, height, count int, format string) [][]byte {
	t.Helper()
	decoded := liveCommand(t, ff, pictures, "-v", "error", "-xerror", "-threads", "1", "-f", format, "-i", "pipe:0", "-vsync", "0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	size := width * height * 3 / 2
	if len(decoded) != count*size {
		t.Fatalf("got %d decoded bytes, want %d pictures", len(decoded), count)
	}
	result := make([][]byte, count)
	for i := range result {
		result[i] = decoded[i*size : i*size+width*height]
	}
	return result
}

func TestValidateClipLengthUsesExistingMetadata(t *testing.T) {
	metadata := assets.Metadata{Kind: "video", VideoDurationSeconds: 2}
	for _, test := range []struct {
		item  config.VirtualItem
		valid bool
	}{
		{config.VirtualItem{File: "clip.mp4", StartMS: 100, DurationMS: 1900, Repeat: 1}, true},
		{config.VirtualItem{File: "clip.mp4", StartMS: 1900, DurationMS: 200, Repeat: 1}, false},
		{config.VirtualItem{File: "clip.mp4", StartMS: -1, DurationMS: 100, Repeat: 1}, false},
	} {
		err := ValidateClipLength(test.item, metadata, 10)
		if (err == nil) != test.valid {
			t.Fatalf("%+v: %v", test.item, err)
		}
	}
}

func nextProgramVideo(t *testing.T, ctx context.Context, sub media.Subscriber) media.AccessUnit {
	t.Helper()
	for {
		frame := nextLiveFrame(t, ctx, sub)
		unit := *frame.Unit
		frame.Release()
		if unit.IsVideo() {
			return unit
		}
	}
}

func waitForProgramEnd(t *testing.T, source *Source) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if source.Snapshot().State == "ended" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("finite program did not stop: %+v", source.Snapshot())
}
