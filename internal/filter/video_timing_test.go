//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	assetcatalog "streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

// The clip starts at 5s and alternates 50 and 150 ms between pictures. Its
// final picture starts at 1.05s and ends at 1.10s. A solid patch identifies
// each displayed frame even when the live camera has a different cadence.
func makeTimingClip(t *testing.T, name string, short, rotated bool) []byte {
	t.Helper()
	ff := ffmpeg(t)
	file := name
	size, seconds := "160x96", "2.5"
	if short {
		seconds = "0.7"
	}
	if rotated {
		size, file = "96x160", filepath.Join(t.TempDir(), "portrait.mp4")
	}
	const signals = "select='not(mod(n,4))+eq(mod(n,4),1)',geq=lum='40+15*N':cb=128:cr=128,setpts=PTS+5/TB,drawbox=x=0:y=0:w=16:h=16:color=white:t=fill"
	args := []string{"-v", "error", "-f", "lavfi", "-i", "color=gray:size=" + size + ":rate=20:duration=1.2",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=" + seconds, "-vf", signals, "-af", "asetpts=PTS+5/TB",
		"-vsync", "0", "-c:v", "libx264", "-threads", "1", "-g", "4", "-bf", "2", "-pix_fmt", "yuv420p", "-c:a", "aac"}
	if filepath.Ext(file) == ".ts" {
		args = append(args, "-mpegts_copyts", "1")
	}
	runCommand(t, exec.CommandContext(t.Context(), ff, append(args, file)...))
	if rotated {
		args := []string{"-v", "error", "-copyts", "-i", file, "-c", "copy", "-metadata:s:v:0", "rotate=90", name}
		// New FFmpeg releases no longer translate the rotate tag into a display matrix.
		if bytes.Contains(runCommand(t, exec.CommandContext(t.Context(), ff, "-hide_banner", "-h", "full")), []byte("-display_rotation")) {
			args = []string{"-v", "error", "-copyts", "-display_rotation", "90", "-i", file, "-c", "copy", name}
		}
		runCommand(t, exec.CommandContext(t.Context(), ff, args...))
	}
	var probe struct {
		Frames []struct {
			PTS string `json:"best_effort_timestamp_time"`
		}
	}
	if err := json.Unmarshal(runCommand(t, exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-select_streams", "V:0",
		"-show_entries", "frame=best_effort_timestamp_time", "-of", "json", name)), &probe); err != nil || len(probe.Frames) != 12 {
		t.Fatalf("invalid fixture, pictures=%d, error=%v", len(probe.Frames), err)
	}
	pixels := runCommand(t, exec.CommandContext(t.Context(), ff, "-v", "error", "-threads", "1", "-i", name, "-map", "0:V:0", "-vsync", "0", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1"))
	if len(pixels) != len(probe.Frames)*timingFrameBytes {
		t.Fatalf("independent decode: %d bytes", len(pixels))
	}
	for i, frame := range probe.Frames {
		sec, err := strconv.ParseFloat(frame.PTS, 64)
		if err != nil || int(math.Round(1000*sec)) != 5000+i/2*200+i%2*50 {
			t.Fatalf("unexpected PTS at %d: %s", i, frame.PTS)
		}
		checkPixel(t, pixels[i*timingFrameBytes:], 160, 80, 48, 40+i*15)
	}
	return pixels
}

func TestFiniteVFRVideoResumesFromSourceClock(t *testing.T) {
	units := sample(t, media.CodecH264, "160x96", 30, 0, 25)
	camera := decodePictures(t, units, 160, 96)
	for _, tc := range []struct {
		name, file string
		resumeMS   int64
	}{
		{"mkv-small-offset", "clip.mkv", 240},
		{"mkv-indexed-seek", "clip.mkv", 720},
		{"ts-prefix", "clip.ts", 720},
		{"past-end", "clip.mkv", 1120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const epoch = 9
			root := t.TempDir()
			t.Setenv("STREAMBRIDGE_ASSETS", root)
			file := filepath.Join(root, tc.file)
			clip := makeTimingClip(t, file, false, false)
			input, output := media.NewFanout(128), media.NewFanout(128)
			input.SetAudioFormat(media.CodecG711A, 8000, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			reader, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("output subscription failed")
			}
			defer reader.Stop()
			var p Processing
			spec := config.Filter{ID: "resume", Layers: []config.FilterLayer{
				{Type: "video", File: tc.file, FullFrame: true, Audio: "asset", PlaybackEpoch: epoch},
				{Type: "mask", Width: 24, Height: 24},
			}}
			voice := cameraTone(t, media.CodecG711A, samplesPerPacket)
			// Each run starts from a real IDR. The second run advances the source
			// clock by the specified interval while keeping the same output reader.
			run := func(offsetMS int64, count int) ([]media.AccessUnit, []media.AccessUnit) {
				worker, stop := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() {
					defer close(done)
					p.RunLimitedWithClock(worker, spec, input, output, nil, nil)
				}()
				defer func() { stop(); <-done }()
				waitActive(t, input, true)
				start := time.Now()
				// Framesync needs later pictures to release the final measured frame.
				for _, unit := range units[:count+2] {
					time.Sleep(time.Until(start.Add(time.Duration(unit.PTS90k-units[0].PTS90k) * time.Second / 90000)))
					unit.Received = time.Now()
					unit.PTS90k += offsetMS * 90
					unit.DTS90k += offsetMS * 90
					if err := input.PublishUnit(unit); err != nil {
						t.Fatal(err)
					}
					for j := range 2 {
						pts := unit.PTS90k + int64(j)*packetTicks
						if err := input.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Received: time.Now(), PTS90k: pts, DTS90k: pts, Payload: voice}); err != nil {
							t.Fatal(err)
						}
					}
				}
				var pictures, audio []media.AccessUnit
				for len(pictures) < count {
					next := nextUnit(t, reader)
					if !next.IsVideo() {
						audio = append(audio, next)
						continue
					}
					wantPTS := units[len(pictures)].PTS90k + offsetMS*90
					if next.PTS90k != wantPTS || next.DTS90k != wantPTS {
						t.Fatalf("picture %d: PTS/DTS %d/%d, want %d", len(pictures), next.PTS90k, next.DTS90k, wantPTS)
					}
					pictures = append(pictures, next)
				}
				return pictures, audio
			}
			run(0, 3)
			lastPTS, available := output.LastPTS()
			if nextPTS := units[0].PTS90k + tc.resumeMS*90; !available || nextPTS <= lastPTS {
				t.Fatalf("fixture source must advance past the previous output: next %d, last %d (available %t)", nextPTS, lastPTS, available)
			}
			progress := p.videoPosition(epoch, tc.file)
			if progress.start != units[0].PTS90k || progress.completed || progress.end <= progress.start {
				t.Fatalf("unexpected initial progress: %+v", progress)
			}
			if tc.resumeMS >= 1100 {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
			durationMS := (progress.end - progress.start) / 90
			if abs := durationMS - 1100; abs < -5 || abs > 5 {
				t.Fatalf("unexpected fixture duration %d ms", durationMS)
			}
			count := int(max(0, durationMS-tc.resumeMS)/40) + 5
			pictures, audio := run(tc.resumeMS, count)
			completed := p.videoPosition(epoch, tc.file)
			if completed.start != progress.start || completed.end != progress.end || !completed.completed || p.Snapshot().Starts != 2 {
				t.Fatalf("lost the original EOF: before=%+v after=%+v stats=%+v", progress, completed, p.Snapshot())
			}
			pixels := decodePictures(t, pictures, 160, 96)
			for i := range pictures {
				ms := tc.resumeMS + int64(i)*40
				frame := pixels[i*timingFrameBytes:]
				checkPixel(t, frame, 160, 8, 8, 16)
				if ms >= durationMS {
					checkPixel(t, frame, 160, 132, 80, int(camera[i*timingFrameBytes+80*160+132]))
					continue
				}
				index := ms / 200 * 2
				if ms%200 >= 50 {
					index++
				}
				checkPixel(t, frame, 160, 80, 48, int(clip[index*timingFrameBytes+48*160+80]))
			}
			var clipTones, cameraTones int
			var firstOffsetMS, largestGapMS int64
			for i, u := range audio {
				pts := (u.PTS90k - progress.start) / 90
				if i == 0 {
					firstOffsetMS = pts - tc.resumeMS
				} else {
					gap := (u.PTS90k - audio[i-1].PTS90k) / 90
					if gap <= 0 {
						t.Fatalf("audio moved backwards at %d ms", pts)
					}
					largestGapMS = max(largestGapMS, gap)
				}
				if pts+40 < durationMS && toneStrength(u, 400) > 1400 {
					clipTones++
				}
				if pts >= durationMS && toneStrength(u, 1000) > 3500 {
					cameraTones++
				}
			}
			if firstOffsetMS < 0 || firstOffsetMS > 40 || largestGapMS > 60 || cameraTones < 3 || tc.resumeMS < durationMS && clipTones < 10 {
				t.Fatalf("sound lost its picture origin: %d ms initial offset, %d ms largest gap, %d clip / %d camera packets", firstOffsetMS, largestGapMS, clipTones, cameraTones)
			}
			t.Logf("resume %d ms, protected camera at EOF %d ms, audio offset %d ms, maximum audio gap %d ms", tc.resumeMS, durationMS, firstOffsetMS, largestGapMS)
		})
	}
}

const timingFrameBytes = 160 * 96 * 3 / 2

func TestSceneVideoTrackTiming(t *testing.T) {
	units := sample(t, media.CodecH264, "160x96", 60, 0, 25)
	camera := decodePictures(t, units, 160, 96)
	for _, tc := range []struct {
		name, file           string
		short, loop, rotated bool
	}{
		{"short-loop", "short.mkv", true, true, false},
		{"long-loop", "long.mkv", false, true, false},
		{"long-once", "once.mkv", false, false, false},
		{"portrait-loop", "phone.mp4", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("STREAMBRIDGE_ASSETS", dir)
			clip := makeTimingClip(t, filepath.Join(dir, tc.file), tc.short, tc.rotated)
			catalog, err := assetcatalog.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			metadata, err := catalog.Probe(t.Context(), tc.file)
			if err != nil || !metadata.Validated || math.Abs(metadata.VideoDurationSeconds-1.1) > 0.001 {
				_ = catalog.Close()
				t.Fatalf("asset probe lost the video track timeline: metadata=%+v error=%v", metadata, err)
			}
			if tc.rotated && metadata.VideoRotation != 90 {
				_ = catalog.Close()
				t.Fatalf("asset probe lost the display matrix: rotation=%d", metadata.VideoRotation)
			}
			handle, err := catalog.OpenVideo(t.Context(), tc.file)
			if err != nil || handle.Metadata.VideoRotation != metadata.VideoRotation {
				if handle != nil {
					_ = handle.Close()
				}
				_ = catalog.Close()
				t.Fatalf("cached asset lost internal video metadata: metadata=%+v handle=%+v error=%v", metadata, handle, err)
			}
			if err := handle.Close(); err != nil {
				_ = catalog.Close()
				t.Fatal(err)
			}
			if err := catalog.Close(); err != nil {
				t.Fatal(err)
			}
			spec := config.Filter{ID: "timing", Layers: []config.FilterLayer{
				{Type: "video", File: tc.file, VideoLoop: tc.loop, FullFrame: true, Audio: "asset", PlaybackEpoch: 1},
				{Type: "mask", X: 20, Y: 20, Width: 40, Height: 30},
			}}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			input, output := media.NewFanout(256), media.NewFanout(256)
			input.SetAudioFormat(media.CodecG711A, 8000, 1)
			reader, ok := output.SubscribeUnits(ctx)
			if !ok {
				cancel()
				t.Fatal("subscribe")
			}
			var processing Processing
			done := make(chan struct{})
			go func() {
				defer close(done)
				processing.RunLimitedWithClock(ctx, spec, input, output, nil, nil)
			}()
			defer func() {
				reader.Stop()
				cancel()
				<-done
			}()
			waitActive(t, input, true)
			voice := cameraTone(t, media.CodecG711A, samplesPerPacket)
			start := time.Now()
			for i, unit := range units {
				time.Sleep(time.Until(start.Add(time.Duration(i) * 40 * time.Millisecond)))
				unit.Received = time.Now()
				if err := input.PublishUnit(unit); err != nil {
					t.Fatal(err)
				}
				for j := range 2 {
					pts := unit.PTS90k + int64(j)*packetTicks
					if err := input.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Received: time.Now(), PTS90k: pts, DTS90k: pts, Payload: voice}); err != nil {
						t.Fatal(err)
					}
				}
			}
			var video []media.AccessUnit
			var lastAudio, maxSkew, gap int64
			var toneCount, silenceCount, cameraCount int
			for len(video) < len(units)-1 {
				u := nextUnit(t, reader)
				if u.IsVideo() {
					if u.PTS90k != units[len(video)].PTS90k || u.DTS90k != u.PTS90k {
						t.Fatalf("picture %d PTS/DTS %d/%d", len(video), u.PTS90k, u.DTS90k)
					}
					video = append(video, u)
					continue
				}
				if len(video) == 0 || u.PTS90k <= lastAudio || u.DTS90k != u.PTS90k {
					t.Fatalf("invalid sound PTS/DTS %d/%d", u.PTS90k, u.DTS90k)
				}
				if lastAudio != 0 {
					gap = max(gap, u.PTS90k-lastAudio)
				}
				lastAudio = u.PTS90k
				delta := lastAudio - video[len(video)-1].PTS90k
				maxSkew = max(maxSkew, delta, -delta)
				ms := (lastAudio - units[0].PTS90k) / 90
				if tc.loop {
					ms %= 1100
				}
				switch {
				case ms >= 1100 && toneStrength(u, 1000) > 3500:
					cameraCount++
				case ms >= 800 && ms < 1100 && tc.short && toneStrength(u, 400) < 100:
					silenceCount++
				case ms >= 100 && ms < 1100 && toneStrength(u, 400) > 1200:
					toneCount++
				}
			}
			stats := processing.Snapshot()
			started, completed := processing.VideoProgress(1)
			reader.Stop()
			waitActive(t, input, false)
			cancel()
			<-done
			if stats.Starts != 1 || stats.MaxGapMS > 250 || processing.Snapshot().PID != 0 {
				t.Fatalf("worker stalled, restarted or retained: %+v", stats)
			}
			pixels := decodePictures(t, video, 160, 96)
			var lastChange, prev, longest, changes int
			for i := range video {
				ms := i * 40
				frame := pixels[i*timingFrameBytes:]
				checkPixel(t, frame, 160, 30, 30, 16)
				if !tc.loop && ms >= 1100 {
					checkPixel(t, frame, 160, 132, 80, int(camera[i*timingFrameBytes+80*160+132]))
					continue
				}
				phase := ms % 1100
				index := phase / 200 * 2
				if phase%200 >= 50 {
					index++
				}
				reference := clip[index*timingFrameBytes:]
				marker := int(frame[48*160+80])
				if abs := marker - int(reference[48*160+80]); abs > 6 || abs < -6 {
					t.Fatalf("frame %d at %d ms: got luma %d, want clip picture %d luma %d", i, ms, marker, index, reference[48*160+80])
				}
				checkPixel(t, frame, 160, 8, 88, int(reference[88*160+8]))
				if marker-prev > 6 || marker-prev < -6 {
					changes++
					longest = max(longest, ms-lastChange)
					lastChange, prev = ms, marker
				}
			}
			t.Logf("video=%d changes=%d longest=%dms wall=%dms audioGap=%dms skew=%dms tone=%d silence=%d camera=%d", len(video), changes, longest, stats.MaxGapMS, gap/90, maxSkew/90, toneCount, silenceCount, cameraCount)
			if gap > 3600 || maxSkew > 10800 || longest > 160 || toneCount < 43 || tc.short && silenceCount < 24 || !tc.loop && (cameraCount < 48 || !started || !completed) {
				t.Fatal("clip did not maintain its picture and sound timeline")
			}
		})
	}
}
