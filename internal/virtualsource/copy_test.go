//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

func TestVirtualSourceCopyKeepsCompressedPictures(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	const width, height, fps, pictures = 160, 96, 12, 12
	file := filepath.Join(directory, "clip.mp4")
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=12:d=1",
		"-c:v", "libx264", "-threads", "1", "-g", "6", "-bf", "0", "-pix_fmt", "yuv420p", file)
	raw := liveCommand(t, ff, nil, "-v", "error", "-i", file, "-an", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	remuxed := liveCommand(t, ff, nil, "-v", "error", "-i", file, "-c:v", "copy", "-an",
		"-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "-f", "flv", "pipe:1")
	var want [][]byte
	if err := ffmpeginfo.ReadFLV(bytes.NewReader(remuxed), "", func(u media.AccessUnit) error {
		want = append(want, u.AnnexB())
		return nil
	}); len(want) != pictures || !errors.Is(err, io.EOF) {
		t.Fatalf("reference produced %d pictures: %v", len(want), err)
	}
	for _, extension := range []string{"mp4", "mkv", "ts"} {
		t.Run(extension, func(t *testing.T) {
			name := "clip." + extension
			if extension != "mp4" {
				liveCommand(t, ff, nil, "-v", "error", "-i", file, "-c:v", "copy", filepath.Join(directory, name))
			}
			source, fanout, stop := startLiveTestSource(t, config.VirtualSource{File: name, VideoMode: "copy"})
			defer stop()
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			sub, ok := fanout.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			onset := time.Now()
			var last time.Time
			var first, gap time.Duration
			var stream bytes.Buffer
			const count = 2*pictures + 2
			for i := range count {
				frame := nextLiveFrame(t, ctx, sub)
				u := *frame.Unit
				payload := u.AnnexB()
				frame.Release()
				if i == 0 {
					first = u.Received.Sub(onset)
				} else {
					gap = max(gap, u.Received.Sub(last))
				}
				last = u.Received
				if !u.IsVideo() || u.PTS90k != int64(i)*90000/fps || u.DTS90k != u.PTS90k || u.Discontinuity != (i == 0) {
					t.Fatalf("picture %d: PTS=%d DTS=%d discontinuity=%v", i, u.PTS90k, u.DTS90k, u.Discontinuity)
				}
				if !bytes.Equal(payload, want[i%pictures]) {
					t.Fatalf("compressed picture %d (phase %d) differs from original: %d bytes versus %d", i, i%pictures, len(payload), len(want[i%pictures]))
				}
				stream.Write(payload)
			}
			snapshot := source.Snapshot()
			if snapshot.VirtualProgram.CopyStarts != 1 || snapshot.VirtualProgram.EncoderStarts != 0 || source.PID() != 0 ||
				snapshot.Width != width || snapshot.Height != height || snapshot.Retries != 0 || gap > 350*time.Millisecond {
				t.Fatalf("unexpected copy runtime or cadence: %+v, %+v, gap %v", snapshot, *snapshot.VirtualProgram, gap)
			}
			for i, luma := range decodeProgram(t, ff, &stream, width, height, count) {
				offset := i % pictures * width * height * 3 / 2
				if !bytes.Equal(luma, raw[offset:offset+width*height]) {
					t.Fatalf("decoded picture %d differs from source", i)
				}
			}
			if _, err := source.Command(ProgramCommand{Action: "pause"}); !errors.Is(err, ErrProgramUnavailable) {
				t.Fatal("copy accepted unsupported pause", err)
			}
			// Continue reading until restart reaches the same reader on a new
			// decoder-safe boundary, without closing that subscription.
			if _, err := source.Command(ProgramCommand{Action: "restart"}); err != nil {
				t.Fatal(err)
			}
			for {
				frame := nextLiveFrame(t, ctx, sub)
				u := *frame.Unit
				payload := u.AnnexB()
				frame.Release()
				if u.Discontinuity {
					if !u.Random || u.PTS90k <= int64(count-1)*90000/fps || !bytes.Equal(payload, want[0]) {
						t.Fatal("invalid restart boundary")
					}
					break
				}
			}
			stop()
			waitForLiveCleanup(t, source, scratch)
			t.Logf("%d zero-loss compressed and decoded pictures across two wraps, first %s, maximum interval %s, zero encoder starts", count, first, gap)
		})
	}
}

func TestVirtualSourceCopyRejectsBeforePublishing(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	for _, test := range []struct {
		name, source string
		args         []string
		width        int
	}{
		{"b-frames", "testsrc2=s=160x96:r=10:d=1", []string{"-bf", "2"}, 0},
		{"size-mismatch", "testsrc2=s=160x96:r=10:d=1", []string{"-bf", "0"}, 320},
		{"variable-rate", "testsrc2=s=160x96:r=10:d=2", []string{"-bf", "0", "-vf", "setpts='PTS+if(gte(N,3),1,0)'", "-vsync", "vfr"}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			name := test.name + ".mp4"
			args := []string{"-v", "error", "-f", "lavfi", "-i", test.source, "-c:v", "libx264", "-threads", "1", "-pix_fmt", "yuv420p"}
			args = append(args, test.args...)
			liveCommand(t, ff, nil, append(args, filepath.Join(directory, name))...)
			source, fanout, stop := startLiveTestSource(t, config.VirtualSource{File: name, VideoMode: "copy", Width: test.width})
			defer stop()
			sub, ok := fanout.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			deadline := time.After(3 * time.Second)
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for source.Snapshot().Retries == 0 {
				select {
				case frame := <-sub.C:
					frame.Release()
					t.Fatal("incompatible copy leaked a picture")
				case <-deadline:
					t.Fatal("incompatible copy did not produce a diagnostic")
				case <-tick.C:
				}
			}
			stop()
			waitForLiveCleanup(t, source, scratch)
		})
	}
}

func TestValidateCopyInheritsOrMatchesMetadata(t *testing.T) {
	info := assets.Metadata{Kind: "video", Validated: true, VideoCodec: "h264", Width: 160, Height: 96, FPS: 12}
	for _, spec := range []config.VirtualSource{
		{File: "clip.mp4", VideoMode: "copy"},
		{File: "clip.mp4", VideoMode: "copy", Width: 160, Height: 96, FPS: 12},
	} {
		if err := ValidateCopy(spec, info); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []assets.Metadata{
		{Kind: "video", VideoCodec: "h264"},
		{Kind: "video", Validated: true, VideoCodec: "h265", Width: 160, Height: 96, FPS: 12},
		{Kind: "video", Validated: true, VideoCodec: "h264", Width: 160, Height: 96, FPS: 12, VideoRotation: 90},
		{Kind: "video", Validated: true, VideoCodec: "h264", Width: 160, Height: 96, FPS: 12, HasBFrames: 2},
		{Kind: "video", Validated: true, VideoCodec: "h264", Width: 3840, Height: 2160, FPS: 30},
	} {
		if err := ValidateCopy(config.VirtualSource{File: "clip.mp4", VideoMode: "copy"}, test); err == nil {
			t.Fatalf("accepted incompatible video %+v", test)
		}
	}
}

func TestVirtualSourceCopyRejectsInvalidG711BeforePublishing(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	catalog, err := assets.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	const tone = "sine=f=600:r=8000:d=1"
	for _, tc := range []struct {
		name, audioInput string
		args             []string
		metadataOK       bool
	}{
		{name: "missing"},
		{name: "wrong-first-codec", audioInput: tone, args: []string{"-map", "0:v", "-map", "1:a", "-map", "1:a", "-c:a:0", "pcm_mulaw", "-c:a:1", "pcm_alaw"}},
		{name: "wrong-rate", audioInput: tone, args: []string{"-c:a", "pcm_alaw", "-ar", "16000"}},
		{name: "wrong-channels", audioInput: tone, args: []string{"-c:a", "pcm_alaw", "-ac", "2"}},
		{name: "short", audioInput: "sine=f=600:r=8000:d=0.6", args: []string{"-c:a", "pcm_alaw", "-af", "asetnsamples=n=160:p=0"}, metadataOK: true},
		{name: "gap", audioInput: tone, args: []string{"-c:a", "pcm_alaw", "-af", "asetnsamples=n=160:p=0,asetpts='PTS+if(gte(N,3200),160,0)'"}, metadataOK: true},
		{name: "audio-leads", audioInput: tone, args: []string{"-c:a", "pcm_alaw", "-af", "asetnsamples=n=160:p=0", "-vf", "setpts=PTS+0.1/TB"}, metadataOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.name + ".mkv"
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=s=96x64:r=10:d=1"}
			if tc.audioInput != "" {
				args = append(args, "-f", "lavfi", "-i", tc.audioInput)
			}
			args = append(args, "-c:v", "libx264", "-threads", "1", "-g", "10", "-bf", "0", "-pix_fmt", "yuv420p")
			args = append(args, tc.args...)
			liveCommand(t, ff, nil, append(args, filepath.Join(directory, name))...)
			info, err := catalog.ProbeForPlayback(t.Context(), name)
			if err != nil {
				t.Fatal(err)
			}
			spec := config.VirtualSource{File: name, VideoMode: "copy", Audio: "g711a"}
			if err := ValidateCopy(spec, info); tc.metadataOK && err != nil || !tc.metadataOK && !errors.Is(err, errCopyAudio) {
				t.Fatalf("unexpected copy metadata validation: %v", err)
			}
			if pictures, err := ValidateCopyStream(t.Context(), ff, directory, name, spec, info); pictures != 0 || !errors.Is(err, errCopyAudio) {
				t.Fatalf("copy validated %d pictures with incompatible audio: %v", pictures, err)
			}
			source, fanout, stop := startLiveTestSource(t, spec)
			defer stop()
			sub, ok := fanout.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			deadline := time.After(3 * time.Second)
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for source.Snapshot().Retries == 0 {
				select {
				case frame := <-sub.C:
					frame.Release()
					t.Fatal("copy published incompatible audio or video")
				case <-deadline:
					t.Fatal("copy did not report incompatible audio")
				case <-tick.C:
				}
			}
			if source.Snapshot().VirtualProgram.CopyStarts != 0 {
				t.Fatal("copy went on air before validating the soundtrack")
			}
			stop()
			waitForLiveCleanup(t, source, scratch)
		})
	}
}

func TestVirtualSourceCopyWithG711KeepsFractionalLoopClock(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	const width, height, fps, pictures = 96, 64, 12, 11
	const expectedSamples = pictures * 8000 / fps
	for _, tc := range []struct {
		codec, encoder, format, audio, pcm string
	}{
		{"h264", "libx264", "h264", "g711a", "pcm_alaw"},
		{"h265", "libx265", "hevc", "g711u", "pcm_mulaw"},
	} {
		t.Run(tc.codec+"/"+tc.audio, func(t *testing.T) {
			if tc.codec == "h265" && CheckHEVC() != nil {
				t.Skip("local FFmpeg lacks libx265")
			}
			name := tc.codec + ".mkv"
			file := filepath.Join(directory, name)
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=s=96x64:r=12:d=0.916666667",
				"-f", "lavfi", "-i", "sine=f=600:r=8000:d=1", "-c:v", tc.encoder,
				"-threads", "1", "-g", "6", "-bf", "0", "-pix_fmt", "yuv420p", "-af",
				fmt.Sprintf("atrim=end_sample=%d,asetnsamples=n=160:p=0", expectedSamples), "-c:a", tc.pcm}
			if tc.codec == "h265" {
				args = append(args, "-x265-params", "pools=none:frame-threads=1:log-level=error:repeat-headers=1:open-gop=0:scenecut=0")
			}
			liveCommand(t, ff, nil, append(args, file)...)
			raw := liveCommand(t, ff, nil, "-v", "error", "-i", file, "-an", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
			source, fanout, stop := startLiveTestSource(t, config.VirtualSource{File: name, VideoMode: "copy", VideoCodec: tc.codec, Audio: tc.audio})
			defer stop()
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			sub, ok := fanout.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			var picturesSeen, loops, samples int64
			var stream bytes.Buffer
			var audio []byte
			var lastPicture time.Time
			var maxGap time.Duration
			for picturesSeen <= 3*pictures {
				frame := nextLiveFrame(t, ctx, sub)
				u := *frame.Unit
				if u.IsVideo() {
					if u.PTS90k != picturesSeen*90000/fps || u.PTS90k != u.DTS90k || u.Discontinuity != (picturesSeen == 0) ||
						picturesSeen%pictures == 0 && !u.DecodableKeyframe() {
						t.Fatalf("picture %d timestamp or boundary: %d/%d, key=%v", picturesSeen, u.PTS90k, u.DTS90k, u.Random)
					}
					if picturesSeen > 0 && picturesSeen%pictures == 0 {
						if samples != expectedSamples {
							t.Fatalf("loop %d carried %d samples, wanted %d", loops, samples, expectedSamples)
						}
						loops++
						samples = 0
					}
					if !lastPicture.IsZero() {
						maxGap = max(maxGap, u.Received.Sub(lastPicture))
					}
					lastPicture = u.Received
					picturesSeen++
					stream.Write(u.AnnexB())
				} else {
					if u.Codec != programAudio(tc.audio) || u.PTS90k != loops*pictures*90000/fps+samples*90000/8000 ||
						u.PTS90k != u.DTS90k || len(u.Payload) != int(min(160, expectedSamples-samples)) {
						t.Fatalf("loop %d audio offset %d: timestamp %d, size %d", loops, samples, u.PTS90k, len(u.Payload))
					}
					samples += int64(len(u.Payload))
					audio = append(audio, u.Payload...)
				}
				frame.Release()
			}
			if loops != 3 || maxGap > 300*time.Millisecond || source.PID() != 0 || source.Starts() != 0 ||
				source.Snapshot().VirtualProgram.CopyStarts != 1 {
				t.Fatalf("loops=%d gap=%v encoder starts=%d snapshot=%+v", loops, maxGap, source.Starts(), source.Snapshot())
			}
			if bytes.Count(audio, audio[:expectedSamples]) != 3 || len(bytes.Trim(audio[:expectedSamples], string(audio[0]))) == 0 {
				t.Fatal("audio did not repeat the original varying content")
			}
			for i, luma := range decodeProgramCodec(t, ff, &stream, width, height, int(picturesSeen), tc.format) {
				offset := i % pictures * width * height * 3 / 2
				if !bytes.Equal(luma, raw[offset:offset+width*height]) {
					t.Fatalf("decoded picture %d differs from source", i)
				}
			}
			sub.Stop()
			waitForLiveCleanup(t, source, scratch)
			t.Logf("%d decoded pictures across %d exact loops, %d audio samples per loop, maximum frame interval %s, zero encoder starts", picturesSeen, loops, expectedSamples, maxGap)
		})
	}
}
