//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestProgramInsertionAbandonedBeforeHandoff(t *testing.T) {
	spec := config.VirtualSource{Clock: "resume", Playlist: []config.VirtualItem{
		{Source: "main", DurationMS: 1500}, {Source: "alert", DurationMS: 600},
	}}
	output := media.NewFanout(8)
	s := New(config.Source{ID: "test", VirtualSource: &spec}, 1, output, nil)
	p, err := s.program(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.setProgram(p)
	s.state.Store(streaming)
	s.programPosition.Store(int64(300 * time.Millisecond))
	sub, ok := output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe")
	}
	request := ProgramCommand{Action: "insert", ItemIndex: 2}
	s.private = true
	if _, err := s.Command(request); err != ErrProgramUnavailable {
		t.Fatalf("private viewer accepted a shared command: %v", err)
	}
	s.private = false
	if status, err := s.Command(request); err != nil || !status.Inserting || !status.Pending {
		t.Fatalf("missing one-shot intent: %+v, %v", status, err)
	}
	// The supervisor has not handed off the pending request to a worker.
	// If the audience leaves now, the next subscriber owns only the cursor.
	sub.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitForLiveCleanup(t, s, t.TempDir())
	restored := s.beginPlayback()
	if restored.insert != nil || !restored.pending || restored.at != 300*time.Millisecond || s.Starts() != 0 {
		t.Fatalf("idle handoff lost the main cursor or retained the insert: %+v", restored)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
}

func TestProgramInsertionSeekAndCancellation(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	for _, clip := range []struct{ name, luminance string }{{"main.mp4", "41+N"}, {"insert.mp4", "120+10*N"}} {
		liveCommand(t, ff, nil, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i",
			"nullsrc=s=80x48:r=10:d=4,geq=lum="+clip.luminance+":cb=128:cr=128",
			"-c:v", "libx264", "-threads", "1", "-g", "10", "-crf", "10", "-bf", "2", filepath.Join(directory, clip.name))
	}
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=yellow:s=80x48",
		"-frames:v", "1", "-threads", "1", filepath.Join(directory, "backup.png"))
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{
			{File: "main.mp4", DurationMS: 3900},
			{File: "insert.mp4", StartMS: 200, DurationMS: 600, Repeat: 4},
			{File: "insert.mp4", DurationMS: 600, Disabled: true},
			{File: "insert.mp4", DurationMS: 600, ValidUntil: time.Now().Add(-time.Minute).Format(time.RFC3339)},
		},
		Clock: "resume", EndAction: "stop", BackupFile: "backup.png", Width: 80, Height: 48, FPS: 10, BitrateKbps: 210, Audio: "g711a",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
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
	var pts, audioEnd int64 = -1, -1
	var sound int
	take := func(boundary, idr bool, levels ...int) {
		t.Helper()
		for i := 0; i < len(levels); {
			frame := nextLiveFrame(t, ctx, sub)
			u := *frame.Unit
			frame.Release()
			if u.IsAudio() {
				if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k < audioEnd || !allBytesEqual(u.Payload) {
					t.Fatalf("bad audio at %d after %d, %d bytes", u.PTS90k, audioEnd, len(u.Payload))
				}
				audioEnd = u.PTS90k + 1800
				sound++
				continue
			}
			if i == 0 && boundary && !u.Discontinuity {
				continue // packet in flight during a supervisor command
			}
			if u.PTS90k <= pts || u.DTS90k != u.PTS90k || u.Discontinuity != (boundary && i == 0) || i == 0 && idr && !u.DecodableKeyframe() {
				t.Fatalf("video %d (%d) PTS/DTS=%d/%d after %d, boundary=%t, keyframe=%t", len(expected), i, u.PTS90k, u.DTS90k, pts, u.Discontinuity, u.DecodableKeyframe())
			}
			if !last.IsZero() {
				maxGap = max(maxGap, u.Received.Sub(last))
			}
			last, pts = u.Received, u.PTS90k
			stream.Write(u.AnnexB())
			expected = append(expected, levels[i])
			i++
		}
	}
	command := func(request ProgramCommand) (position int64, returnItem int, paused bool) {
		t.Helper()
		status, err := source.Command(request)
		if err != nil || !status.Pending {
			t.Fatalf("command %s: %+v %v", request.Action, status, err)
		}
		if status.Inserting != (request.Action == "insert") {
			t.Fatalf("wrong insertion intent after %s: %+v", request.Action, status)
		}
		return status.PositionMS, status.ReturnItemIndex, status.ReturnPaused
	}
	take(true, true, 41, 42)
	for _, bad := range []ProgramCommand{
		{Action: "insert", ItemIndex: -1}, {Action: "insert", ItemIndex: 3}, {Action: "insert", ItemIndex: 4},
		{Action: "seek"}, {Action: "seek", PositionMS: new(int64(-1))}, {Action: "seek", PositionMS: new(int64(6300))},
		{Action: "seek", PositionMS: new(int64(6301))}, {Action: "pause", PositionMS: new(int64(1))},
		{Action: "seek", PositionMS: new(int64(6900))}, {Action: "seek", PositionMS: new(int64(1<<63 - 1))},
	} {
		if _, err := source.Command(bad); err != ErrProgramCommand {
			t.Fatalf("accepted invalid command %+v: %v", bad, err)
		}
	}
	if _, err := source.Command(ProgramCommand{Action: "cancel_insert"}); err != ErrProgramUnavailable {
		t.Fatalf("cancel with no insertion: %v", err)
	}
	command(ProgramCommand{Action: "seek", PositionMS: new(int64(799))})
	take(true, true, 48, 49)
	at, _, _ := command(ProgramCommand{Action: "pause"})
	frozen := 41 + int(at/100)
	take(true, true, frozen, frozen)
	if status := source.Snapshot().VirtualProgram; !status.Paused || status.PositionMS != at || status.EncoderPID != 0 {
		t.Fatalf("incorrect pause: %+v", status)
	}
	if got, item, paused := command(ProgramCommand{Action: "insert", ItemIndex: 2}); got != at || item != 1 || !paused {
		t.Fatalf("paused cursor lost at insertion: position=%d returnItem=%d paused=%v", got, item, paused)
	}
	take(true, true, 140, 150)
	if status := source.Snapshot().VirtualProgram; !status.Inserting || status.Paused || status.Pending || status.ItemIndex != 2 || status.PositionMS != at || status.ItemDurationMS != 600 {
		t.Fatalf("invalid insertion state: %+v", status)
	}
	for _, action := range []string{"pause", "resume", "next", "previous", "insert"} {
		if _, err := source.Command(ProgramCommand{Action: action}); err != ErrProgramUnavailable {
			t.Fatalf("accepted %q during insertion: %v", action, err)
		}
	}
	take(false, false, 160, 170, 180, 190)
	take(false, true, frozen, frozen)
	if status := source.Snapshot().VirtualProgram; status.Inserting || !status.Paused || status.Pending || status.ItemIndex != 1 || status.PositionMS != at {
		t.Fatalf("completed insertion failed to restore pause: %+v", status)
	}
	command(ProgramCommand{Action: "insert", ItemIndex: 2})
	take(true, true, 140)
	command(ProgramCommand{Action: "cancel_insert"})
	take(true, true, frozen, frozen)
	command(ProgramCommand{Action: "insert", ItemIndex: 2})
	take(true, true, 140)
	command(ProgramCommand{Action: "backup"})
	take(true, true, 210, 210)
	command(ProgramCommand{Action: "restore"})
	take(true, true, frozen, frozen)
	command(ProgramCommand{Action: "resume"})
	take(true, true, frozen, frozen+1)
	at, item, paused := command(ProgramCommand{Action: "insert", ItemIndex: 2})
	if item != 1 || paused {
		t.Fatalf("incorrect running return point: %d %v", item, paused)
	}
	take(true, true, 140, 150)
	sub.Stop()
	waitForLiveCleanup(t, source, scratch)
	if status := source.Snapshot().VirtualProgram; status.Inserting || status.PositionMS != at || status.EncoderPID != 0 {
		t.Fatalf("idle insertion was not released: %+v", status)
	}
	sub, ok = output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe after insertion")
	}
	defer sub.Stop()
	// Exclude the deliberate unsubscribe window from the stall measurement.
	last = time.Time{}
	take(true, true, 41+int(at/100), 42+int(at/100))
	// The last millisecond of the round is still on the last picture of
	// the active repeat. It must not cross into the expired item or end early.
	command(ProgramCommand{Action: "seek", PositionMS: new(int64(6299))})
	take(true, true, 190)
	waitForProgramEnd(t, source)
	if source.Snapshot().Retries != 0 || maxGap > 800*time.Millisecond {
		t.Fatalf("insertion or seek stalled: gap=%s, retries=%d", maxGap, source.Snapshot().Retries)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	decoded := decodeProgram(t, ff, &stream, 80, 48, len(expected))
	for i, want := range expected {
		if got := int(decoded[i][80*24+40]); max(got-want, want-got) > 2 {
			t.Errorf("picture %d luma: got %d, want %d", i, got, want)
		}
	}
	t.Logf("%d decoded pictures, %d PCMA packets, longest switch interval %v excluding unsubscribe", len(decoded), sound, maxGap)
}

func TestProgramInsertionRestartsOnlyEndingLiveRendition(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=80x48", "-frames:v", "1", "-threads", "1", filepath.Join(directory, "red.png"))
	makeFeed := func(luma int) []media.AccessUnit {
		return cameraFixture(t, ff, media.CodecH264, "nullsrc=", 10, 5, fmt.Sprintf("geq=lum=%d+5*N:cb=128:cr=128", luma))
	}
	first, replacement := makeFeed(100), makeFeed(170)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{{File: "red.png", DurationMS: 600}}, Clock: "resume",
		EndAction: "source", EndSource: "camera", EndFilter: "privacy",
		Width: 80, Height: 48, FPS: 10, BitrateKbps: 210, Audio: "g711a",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	old, current, raw := media.NewFanout(48), media.NewFanout(48), media.NewFanout(48)
	for _, feed := range []*media.Fanout{old, current, raw} {
		feed.SetAudioFormat(media.CodecG711A, 8000, 1)
	}
	source.SetInputs(map[string]*media.Fanout{"camera": raw, "camera/privacy": old})
	defer sendCamera(ctx, old, first, 10, media.CodecG711A)()
	defer sendCamera(ctx, current, replacement, 10, media.CodecG711A)()
	defer sendCamera(ctx, raw, first, 10, media.CodecG711A)()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var stream bytes.Buffer
	var expected []int
	var gap time.Duration
	var last time.Time
	var pts, audioEnd int64 = -1, -1
	take := func(boundary, random bool, luma ...int) {
		t.Helper()
		for i := 0; i < len(luma); {
			f := nextLiveFrame(t, ctx, sub)
			u := *f.Unit
			f.Release()
			if u.Placeholder || raw.Active() {
				t.Fatal("output fell back to a slate or the raw camera")
			}
			if !u.IsVideo() {
				if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k < audioEnd {
					t.Fatalf("audio overlap at %d after %d", u.PTS90k, audioEnd)
				}
				audioEnd = u.PTS90k + 1800
				continue
			}
			if i == 0 && boundary && !u.Discontinuity {
				continue
			}
			if u.PTS90k <= pts || i == 0 && random && !u.DecodableKeyframe() || u.Discontinuity != (i == 0 && boundary) {
				t.Fatalf("picture %d: PTS %d after %d, IDR=%t, boundary=%t", i, u.PTS90k, pts, u.DecodableKeyframe(), u.Discontinuity)
			}
			if !last.IsZero() {
				gap = max(gap, u.Received.Sub(last))
			}
			last, pts = u.Received, u.PTS90k
			stream.Write(u.AnnexB())
			expected = append(expected, luma[i])
			i++
		}
	}
	take(true, true, 81, 81, 81, 81, 81, 81)
	take(false, true, 100, 105, 110)
	status, err := source.Command(ProgramCommand{Action: "insert", ItemIndex: 1})
	if err != nil || !status.Inserting || status.PositionMS != 600 || status.ReturnItemIndex != 0 {
		t.Fatalf("cannot insert from end source: %+v, %v", status, err)
	}
	take(true, true, 81, 81)
	source.SetInputs(map[string]*media.Fanout{"camera": raw, "camera/privacy": current})
	if old.Active() || current.Active() || raw.Active() {
		t.Fatal("live input kept a subscription during the inserted asset")
	}
	take(false, false, 81, 81, 81, 81)
	take(false, true, 170, 175, 180, 185)
	program := source.Snapshot().VirtualProgram
	if program.Inserting || program.Pending || program.PositionMS != 600 || program.LiveSource != "camera" || !current.Active() || source.Snapshot().Retries != 0 || gap > 800*time.Millisecond {
		t.Fatalf("insertion did not return to the active privacy rendition: %+v, longest gap=%v", program, gap)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	if old.Active() || current.Active() || raw.Active() {
		t.Fatal("live input retained a subscription after shutdown")
	}
	pictures := decodeProgram(t, ff, &stream, 80, 48, len(expected))
	for i, want := range expected {
		if got := int(pictures[i][24*80+40]); max(want-got, got-want) > 2 {
			t.Errorf("picture %d luma=%d, want %d", i, got, want)
		}
	}
	t.Logf("%d decoded frames, longest gap %v, workers released", len(pictures), gap)
}
