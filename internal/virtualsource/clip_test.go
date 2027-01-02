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

func liveVideoFixture(t *testing.T, ff, directory string) []byte {
	t.Helper()
	name := filepath.Join(directory, "live.mp4")
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=10:d=1.2",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=0.7", "-c:v", "libx264", "-threads", "1", "-g", "12", "-bf", "2", "-c:a", "aac", name)
	return liveCommand(t, ff, nil, "-v", "error", "-threads", "1", "-i", name, "-an", "-vsync", "0", "-pix_fmt", "yuv420p", "-threads", "1", "-f", "rawvideo", "pipe:1")
}

func TestVirtualSourceClipsAndEndingStills(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	original := liveVideoFixture(t, ff, directory)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=yellow:s=80x96", "-frames:v", "1", "-threads", "1", filepath.Join(directory, "ending.png"))
	for _, action := range []string{"hold", "image", "loop"} {
		t.Run(action, func(t *testing.T) {
			spec := config.VirtualSource{File: "live.mp4", StartMS: 200, DurationMS: 500, Audio: "g711a", Width: 160, Height: 96, FPS: 10, BitrateKbps: 500, EndAction: action}
			if action == "image" {
				spec.EndFile = "ending.png"
			}
			if action == "loop" {
				spec.Playlist = []config.VirtualItem{
					{File: "missing.mp4", Repeat: 100},
					{File: "live.mp4", StartMS: spec.StartMS, DurationMS: spec.DurationMS, Repeat: 2},
					{File: "live.mp4", StartMS: 1500},
				}
				spec.File, spec.StartMS, spec.DurationMS = "", 0, 0
			}
			source, output, stop := startLiveTestSource(t, spec)
			sub, ok := output.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var frames bytes.Buffer
			var video, audio, tone, quiet int
			var last time.Time
			var gap time.Duration
			for video < 12 {
				f := nextLiveFrame(t, ctx, sub)
				u := *f.Unit
				f.Release()
				if u.IsVideo() {
					if u.PTS90k != int64(video)*9000 || u.Discontinuity != (video == 0) {
						t.Fatalf("bad video cadence at %d PTS=%d, boundary=%v, snapshot=%+v", video, u.PTS90k, u.Discontinuity, source.Snapshot())
					}
					if !last.IsZero() {
						gap = max(gap, u.Received.Sub(last))
					}
					last = u.Received
					frames.Write(u.AnnexB())
					video++
					if action == "hold" && video == 1 {
						// Replacing the catalog asset during playout must not
						// change the final held picture or require reopening it.
						live := filepath.Join(directory, "live.mp4")
						if err := os.Rename(live, live+".old"); err != nil {
							t.Fatal(err)
						}
						defer func() {
							if err := os.Rename(live+".old", live); err != nil {
								t.Error(err)
							}
						}()
					}
				} else {
					if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k != int64(audio)*1800 {
						t.Fatalf("bad audio cadence at %d PTS=%d, length=%d", audio, u.PTS90k, len(u.Payload))
					}
					if !allBytesEqual(u.Payload) {
						tone++
					} else if audio >= 25 {
						quiet++
					}
					audio++
				}
			}
			snap := source.Snapshot()
			if action != "loop" {
				if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 || source.PID() != 0 {
					t.Fatalf("on-air ending retained files or encoder: %d files, pid=%d, %v", len(files), source.PID(), err)
				}
				if action == "hold" && source.Starts() != 1 {
					t.Fatalf("end hold required %d encoders", source.Starts())
				}
			}
			stop()
			waitForLiveCleanup(t, source, scratch)
			if gap > 500*time.Millisecond || tone < 20 || audio < 53 || snap.Retries != 0 {
				t.Fatalf("cadence failed, max interval %s, %d audio, %d tone, %d retries", gap, audio, tone, snap.Retries)
			}
			if action == "loop" {
				if snap.VirtualProgram.SkippedItems != 2 || tone < 48 || snap.VirtualProgram.CycleMS != 1000 {
					t.Fatalf("incorrect repeated program, tone=%d, %+v", tone, snap.VirtualProgram)
				}
			} else if quiet < 27 || snap.VirtualProgram.PositionMS != 500 {
				t.Fatalf("end track or offset invalid: %d silent packets, %+v", quiet, snap.VirtualProgram)
			}
			pictures := decodeProgram(t, ff, &frames, 160, 96, video)
			for i, luma := range pictures {
				sample := min(i, 4) + 2
				if action == "loop" {
					sample = i%5 + 2
				}
				if action == "image" && i >= 5 {
					if luma[0] > 25 || luma[80] < 180 {
						t.Fatalf("wrong or unpadded ending card at %d", i)
					}
					continue
				}
				offset := sample * 160 * 96 * 3 / 2
				if mean := pixelDistance(luma, original[offset:offset+160*96]); mean > 2 {
					t.Fatalf("wrong clip phase at frame %d, expected source %d, luma distance %.2f", i, sample, mean)
				}
			}
			t.Logf("%d decoded pictures, %d PCMA packets (%d tone, %d ending silence), max gap %s, starts %d", video, audio, tone, quiet, gap, source.Starts())
		})
	}
}

func TestVirtualSourceResumeFromNextUnseenFrame(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	liveVideoFixture(t, ff, directory)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{File: "live.mp4", Clock: "resume", Width: 160, Height: 96, FPS: 10, BitrateKbps: 500})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var frames bytes.Buffer
	var count int
	for round, n := range []int{4, 11, 3} {
		sub, ok := output.SubscribeUnits(t.Context())
		if !ok {
			t.Fatal("subscribe")
		}
		for i := range n {
			u := nextProgramVideo(t, ctx, sub)
			if i == 0 && (!u.Discontinuity || !u.Random) || u.PTS90k != int64(count)*9000 {
				t.Fatalf("round %d, picture %d: PTS %d, boundary=%v", round, i, u.PTS90k, u.Discontinuity)
			}
			frames.Write(u.AnnexB())
			count++
		}
		sub.Stop()
		waitForLiveCleanup(t, source, scratch)
		if got := source.Snapshot().VirtualProgram.PositionMS; got != int64((count-1)%12)*100 {
			t.Fatalf("round %d: idle offset %d, want last displayed at %d", round, got, (count-1)%12*100)
		}
	}
	stop()
	pictures := decodeProgram(t, ff, &frames, 160, 96, count)
	for i := 0; i+12 < len(pictures); i++ {
		if pixelDistance(pictures[i], pictures[i+12]) > 1.5 || pixelDistance(pictures[i], pictures[i+1]) < 1.5 {
			t.Fatalf("rejoin lost the expected phase at %d", i)
		}
	}
	t.Logf("%d pictures over 3 subscriptions, %d starts including the partial clip and native loop", count, source.Starts())
}

func TestVirtualSourceHoldFractionalAudioBoundary(t *testing.T) {
	checkHoldFractionalAudioBoundary(t, "h264", "h264")
}

func TestHEVCHoldFractionalAudioBoundary(t *testing.T) {
	if err := CheckHEVC(); err != nil {
		t.Skip(err)
	}
	checkHoldFractionalAudioBoundary(t, "h265", "hevc")
}

func checkHoldFractionalAudioBoundary(t *testing.T, codec, format string) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	original := liveVideoFixture(t, ff, directory)
	// Seven pictures at 13 fps end inside the 27th audio packet. Check
	// that the tail is padded once and the static track picks up in phase.
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		File: "live.mp4", VideoCodec: codec, DurationMS: 500, Audio: "g711u", Width: 160, Height: 96, FPS: 13, BitrateKbps: 500, EndAction: "hold",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures bytes.Buffer
	var audio, video int
	var last time.Time
	var gap time.Duration
	for video < 22 {
		frame := nextLiveFrame(t, ctx, sub)
		u := *frame.Unit
		frame.Release()
		if u.IsAudio() {
			if u.Codec != media.CodecG711U || u.PTS90k != int64(audio)*1800 || len(u.Payload) != 160 {
				t.Fatalf("partial or shifted packet %d at %d: %d bytes", audio, u.PTS90k, len(u.Payload))
			}
			if audio >= 27 && (!allBytesEqual(u.Payload) || u.Payload[0] != 0xff) {
				t.Fatalf("non-silent hold packet %d", audio)
			}
			audio++
			continue
		}
		wantPTS := int64(video) * 90000 / 13
		if u.Discontinuity != (video == 0) || video == 7 && !u.DecodableKeyframe() || max(u.PTS90k-wantPTS, wantPTS-u.PTS90k) > 1800 {
			t.Fatalf("video %d PTS=%d want %d, boundary=%v, keyframe=%v", video, u.PTS90k, wantPTS, u.Discontinuity, u.DecodableKeyframe())
		}
		if !last.IsZero() {
			gap = max(gap, u.Received.Sub(last))
		}
		last = u.Received
		pictures.Write(u.AnnexB())
		video++
	}
	if gap > 500*time.Millisecond || audio < 80 || source.PID() != 0 || source.Starts() != 1 || source.Snapshot().Retries != 0 {
		t.Fatalf("unexpected hold: gap %v, packets %d, status %+v", gap, audio, source.Snapshot().VirtualProgram)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	decoded := decodeProgramCodec(t, ff, &pictures, 160, 96, video, format)
	for i, luma := range decoded {
		index := min(i, 6) * 10 / 13
		start := index * 160 * 96 * 3 / 2
		if distance := pixelDistance(luma, original[start:start+160*96]); distance > 2 {
			t.Errorf("frame %d expected picture %d, distance %.2f", i, index, distance)
		}
	}
	t.Logf("13 fps, %d decoded pictures, %d complete PCMU packets, max gap %s", video, audio, gap)
}

func TestVirtualProgramClockAndNoSlotBeforeAirtime(t *testing.T) {
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	var source Source
	source.programStart = start
	source.progress.Store(int64(1500 * time.Millisecond))
	for mode, offset := range map[string]time.Duration{"wall": 4 * time.Hour, "advance": 4 * time.Hour, "shared": 0, "resume": 1500 * time.Millisecond} {
		source.spec.Clock = mode
		if got := source.programOffset(start.Add(4 * time.Hour)); got != offset {
			t.Fatalf("%s advanced by %v, want %v", mode, got, offset)
		}
	}
	before := len(workers)
	spec := config.VirtualSource{File: "unused.mp4", Clock: "wall", StartAt: time.Now().Add(time.Hour).Format(time.RFC3339)}
	scheduledSource, fanout, stop := startLiveTestSource(t, spec)
	sub, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscription")
	}
	defer sub.Stop()
	deadline := time.Now().Add(time.Second)
	for scheduledSource.Snapshot().State != "scheduled" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if scheduledSource.Snapshot().State != "scheduled" || len(workers) != before || scheduledSource.Starts() != 0 {
		t.Fatal("scheduled playback reserved a worker or opened assets before airtime")
	}
	stop()
}
