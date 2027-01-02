//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestProgramAirtimeKeepsActiveAdmission(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=green:s=96x64",
		"-frames:v", "1", "-threads", "1", filepath.Join(directory, "backup.png"))
	liveCommand(t, ff, nil, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i",
		"testsrc2=s=320x180:r=10:d=6,drawbox=x=0:y=0:w=iw:h=90:c=blue:t=fill",
		"-c:v", "libx264", "-threads", "1", "-g", "5", "-bf", "2", filepath.Join(directory, "lineup.mp4"))
	// One unrelated channel has a reservation. A third channel waits for
	// capacity after the emergency card has already reached its audience.
	workers <- struct{}{}
	defer func() { <-workers }()
	start := time.Now().Add(1300 * time.Millisecond)
	end := start.Add(1850 * time.Millisecond)
	first, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{{File: "lineup.mp4", StartMS: 200, DurationMS: 4200, SpeedPct: 150,
			Repeat: 3, Weight: 2, Rotate: 90, Mirror: "horizontal", VolumePct: new(0),
			ValidFrom: start.Format(time.RFC3339Nano), ValidUntil: end.Format(time.RFC3339Nano)}},
		Order: "weighted", Seed: 27, Clock: "resume", Fit: "cover", Width: 320, Height: 180, FPS: 10,
		Audio: "g711a", BitrateKbps: 540, EndAction: "image", EndFile: "backup.png", BackupFile: "backup.png",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe to broadcast")
	}
	defer sub.Stop()
	previous := nextProgramVideo(t, ctx, sub)
	if !first.Snapshot().VirtualProgram.AutoBackup || !previous.DecodableKeyframe() {
		t.Fatal("broadcast must start from the emergency card")
	}
	var stream bytes.Buffer
	stream.Write(previous.AnnexB())
	waiter, queuedOutput, closeWaiter := startLiveTestSource(t, config.VirtualSource{File: "backup.png", Width: 80, Height: 48, FPS: 10})
	pending, ok := queuedOutput.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe to queued channel")
	}
	defer pending.Stop()
	for waiter.state.Load() != queued {
		if time.Now().After(start) {
			t.Fatal("no queued channel before the scheduled opening")
		}
		time.Sleep(5 * time.Millisecond)
	}
	count, opening := 1, 0
	var gap time.Duration
	var audio int
	var audioEnd int64
	for {
		frame := nextLiveFrame(t, ctx, sub)
		unit := *frame.Unit
		frame.Release()
		if unit.IsAudio() {
			if unit.PTS90k < audioEnd || len(unit.Payload) != 160 || !allBytesEqual(unit.Payload) {
				t.Fatalf("invalid PCMA packet at %d after %d", unit.PTS90k, audioEnd)
			}
			audio++
			audioEnd = unit.PTS90k + 1800
			continue
		}
		if unit.PTS90k != previous.PTS90k+9000 || unit.DTS90k != unit.PTS90k || unit.PTS90k-audioEnd > 9000 {
			t.Fatalf("video %d after %d, audio end %d", unit.PTS90k, previous.PTS90k, audioEnd)
		}
		gap = max(gap, unit.Received.Sub(previous.Received))
		previous = unit
		if unit.Discontinuity && !unit.DecodableKeyframe() {
			t.Fatal("handover lacks parameter sets and a random-access picture")
		}
		if opening == 0 && !unit.Received.Before(start) {
			if !unit.Discontinuity {
				t.Fatal("previous backup picture escaped its deadline")
			}
			opening = count
		}
		stream.Write(unit.AnnexB())
		count++
		if !unit.Received.Before(end) {
			if !unit.Discontinuity || !first.Snapshot().VirtualProgram.AutoBackup {
				t.Fatal("late or missing backup picture")
			}
			break
		}
	}
	snapshot := first.Snapshot()
	timing := snapshot.VirtualProgram.LastAirtime
	if waiter.Starts() != 0 || snapshot.Retries != 0 || opening == 0 || count-opening < 12 || audio < 100 || gap > 700*time.Millisecond ||
		timing == nil || timing.At != start.Format(time.RFC3339Nano) || timing.ItemIndex != 1 || timing.TotalMS > 650 || timing.AdmissionMS != 0 {
		t.Fatalf("handover stalled: %+v, pictures %d, opening %d, audio %d, gap %v", timing, count, opening, audio, gap)
	}
	stop()
	if unit := nextProgramVideo(t, ctx, pending); !unit.DecodableKeyframe() {
		t.Fatal("queued channel did not take the first released admission")
	}
	closeWaiter()
	waitForLiveCleanup(t, waiter, scratch)
	waitForLiveCleanup(t, first, scratch)
	pictures := decodeProgram(t, ff, &stream, 320, 180, count)
	if pixelDistance(pictures[0], pictures[count-1]) > 1 || pixelDistance(pictures[0], pictures[opening]) < 5 {
		t.Fatal("backup or programme pixels differ from the intended handover")
	}
	var changes int
	for i := opening + 1; i < count-1; i++ {
		if pixelDistance(pictures[i], pictures[i-1]) > 0.1 {
			changes++
		}
	}
	if changes < 9 {
		t.Fatalf("only %d changing frames", changes)
	}
	t.Logf("%d decoded frames, %d moving transitions, %d PCMA packets, max gap %v, opening %+v", count, changes, audio, gap, *timing)
}

func TestProgramAvailabilityCancelsHeldPictureAndResumes(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	for name, color := range map[string]string{"red.png": "red", "blue.png": "blue", "yellow.png": "yellow"} {
		liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c="+color+":s=80x48",
			"-frames:v", "1", "-threads", "1", filepath.Join(directory, name))
	}
	for _, backup := range []string{"", "blue.png", "unavailable.png"} {
		t.Run(backup, func(t *testing.T) {
			baseline := len(workers)
			firstUntil := time.Now().Add(1100 * time.Millisecond)
			secondFrom := firstUntil.Add(1500 * time.Millisecond)
			secondUntil := secondFrom.Add(650 * time.Millisecond)
			source, output, stop := startLiveTestSource(t, config.VirtualSource{
				Playlist: []config.VirtualItem{
					{File: "red.png", DurationMS: 5000, ValidUntil: firstUntil.Format(time.RFC3339Nano)},
					{File: "yellow.png", DurationMS: 5000, ValidFrom: secondFrom.Format(time.RFC3339Nano), ValidUntil: secondUntil.Format(time.RFC3339Nano)},
				}, BackupFile: backup, EndAction: "hold", Width: 80, Height: 48, FPS: 10, BitrateKbps: 200, Audio: "g711a",
			})
			sub, ok := output.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("subscribe to program")
			}
			defer sub.Stop()
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			first := nextProgramVideo(t, ctx, sub)
			if _, err := source.Command(ProgramCommand{Action: "backup", BackupFile: "red.png"}); err != ErrProgramCommand {
				t.Fatalf("restricted image accepted as manual backup: %v", err)
			}
			if _, err := source.Command(ProgramCommand{Action: "pause"}); err != nil {
				t.Fatal(err)
			}
			var stream bytes.Buffer
			stream.Write(first.AnnexB())
			previous := first.PTS90k
			var audioEnd int64
			readAfter := func(from time.Time) media.AccessUnit {
				t.Helper()
				for {
					frame := nextLiveFrame(t, ctx, sub)
					unit := *frame.Unit
					frame.Release()
					if !unit.IsVideo() {
						if unit.PTS90k < audioEnd || len(unit.Payload) != 160 || !allBytesEqual(unit.Payload) {
							t.Fatalf("overlapping or invalid silence packet at %d after %d", unit.PTS90k, audioEnd)
						}
						audioEnd = unit.PTS90k + 1800
						continue
					}
					if unit.PTS90k <= previous {
						t.Fatalf("non-monotonic video PTS %d after %d", unit.PTS90k, previous)
					}
					previous = unit.PTS90k
					if unit.Received.Before(from) {
						continue
					}
					if !unit.Random || len(unit.NALUs) < 3 || unit.NALUs[0][0]&31 != 7 || unit.NALUs[1][0]&31 != 8 {
						t.Fatal("schedule handover needs an SPS/PPS and IDR")
					}
					stream.Write(unit.AnnexB())
					return unit
				}
			}
			readAfter(firstUntil)
			if _, err := source.Command(ProgramCommand{Action: "jump", ItemIndex: 1}); err != ErrProgramCommand {
				t.Fatalf("expired item can still be selected: %v", err)
			}
			if backup == "blue.png" {
				if snap := source.Snapshot().VirtualProgram; !snap.AutoBackup || snap.Paused || snap.EncoderPID != 0 || *snap.EligibleItems != 0 {
					t.Fatalf("invalid auto backup state: %+v", snap)
				}
			} else {
				for deadline := time.Now().Add(800 * time.Millisecond); source.Snapshot().State != "scheduled" && time.Now().Before(deadline); {
					time.Sleep(5 * time.Millisecond)
				}
				snap := source.Snapshot()
				if snap.State != "scheduled" || source.PID() != 0 || len(workers) != baseline || snap.VirtualProgram.Paused {
					t.Fatalf("standby did not release its process and admission: %+v", snap)
				}
			}
			readAfter(secondFrom)
			readAfter(secondUntil)
			wantFallback := byte(16)
			if backup == "blue.png" {
				wantFallback = 41
			} else if backup == "" {
				waitForProgramEnd(t, source)
			}
			pictures := decodeProgram(t, ff, &stream, 80, 48, 4)
			for i, expected := range []byte{81, wantFallback, 210, wantFallback} {
				if delta := int(pictures[i][0]) - int(expected); delta < -2 || delta > 2 {
					t.Errorf("frame %d Y=%d wants %d", i, pictures[i][0], expected)
				}
			}
			stop()
			waitForLiveCleanup(t, source, scratch)
		})
	}
}
