//go:build !lite && !liteweb

package virtualsource

import (
	"bufio"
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
	"time"

	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

func TestHEVCPreflightRejectsMissingEncoder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX encoder listing fixture")
	}
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho ' V..... libx264'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", fake)
	if err := CheckHEVC(); err == nil || !strings.Contains(err.Error(), "libx265") {
		t.Fatalf("missing libx265 should reject H.265 before playback: %v", err)
	}
}

func failFirstProgramSeek(t *testing.T, ff string) {
	t.Helper()
	if os.Getenv("STREAMBRIDGE_FFPROBE") == "" {
		probe, err := exec.LookPath("ffprobe")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("STREAMBRIDGE_FFPROBE", probe)
	}
	// Use a private symlink so paths containing spaces or shell characters
	// never become part of the script. Only the first seek is affected.
	wrapper := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.Symlink(ff, wrapper+".real"); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
for arg do
    if [ "$arg" = -ss ] && mkdir "$0.failed" 2>/dev/null; then
        exit 1
    fi
done
exec "$0.real" "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", wrapper)
	t.Cleanup(func() {
		if _, err := os.Stat(wrapper + ".failed"); err != nil {
			t.Error("the one-shot seek failure did not run")
		}
	})
}

// The first child seeking back to the interrupted program exits before writing
// a frame. The retry must keep that cursor, the subscription and both clocks.
// A fresh play from the beginning would also produce valid IDRs.
func TestHEVCRestoreRetriesFromInterruptedPicture(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX one-shot encoder fixture")
	}
	ff, root, scratch := liveTestEnvironment(t, true)
	if err := CheckHEVC(); err != nil {
		t.Skip(err)
	}
	liveCommand(t, ff, nil, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i",
		"nullsrc=s=160x96:r=10:d=4,geq=lum=40+4*N:cb=128:cr=128", "-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=4",
		"-c:v", "libx264", "-threads", "1", "-g", "10", "-bf", "2", "-crf", "12", "-c:a", "aac", filepath.Join(root, "moving.mp4"))
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=white:s=160x96", "-frames:v", "1", "-threads", "1", filepath.Join(root, "standby.png"))
	failFirstProgramSeek(t, ff)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{{File: "moving.mp4", DurationMS: 3500}}, BackupFile: "standby.png",
		Width: 160, Height: 96, FPS: 10, BitrateKbps: 210, Audio: "g711a", VideoCodec: "h265",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var pictures bytes.Buffer
	var previous time.Time
	var gap time.Duration
	var videoPTS, audioPTS int64 = -1, -1
	var resumeMS int64
	const count = 6
	for stage, action := range []string{"", "backup", "restore"} {
		if action != "" {
			intent, err := source.Command(ProgramCommand{Action: action})
			if err != nil {
				t.Fatal(err)
			}
			if action == "backup" {
				resumeMS = intent.PositionMS
			} else if intent.PositionMS != resumeMS {
				t.Fatalf("restore position=%d want=%d", intent.PositionMS, resumeMS)
			}
		}
		audio := 0
		for i := 0; i < count; {
			frame := nextLiveFrame(t, ctx, sub)
			unit := *frame.Unit
			frame.Release()
			if i == 0 && !unit.Discontinuity {
				continue // queued before the command
			}
			if unit.IsAudio() {
				if unit.Codec != media.CodecG711A || len(unit.Payload) != 160 || unit.PTS90k <= audioPTS || allBytesEqual(unit.Payload) != (stage == 1) {
					t.Fatalf("invalid PCMA in stage %d at %d", stage, unit.PTS90k)
				}
				audioPTS = unit.PTS90k
				audio++
				continue
			}
			if unit.Discontinuity != (i == 0) || i == 0 && !unit.DecodableKeyframe() || unit.PTS90k <= videoPTS || unit.PTS90k-videoPTS > 27000 || unit.PTS90k != unit.DTS90k {
				t.Fatalf("invalid video boundary or clock in stage %d at %d", stage, unit.PTS90k)
			}
			if !previous.IsZero() {
				gap = max(gap, unit.Received.Sub(previous))
			}
			previous, videoPTS = unit.Received, unit.PTS90k
			pictures.Write(unit.AnnexB())
			i++
		}
		if audio < 20 || videoPTS-audioPTS > 9000 || audioPTS-videoPTS > 9000 {
			t.Fatalf("stage %d PCMA packets=%d skew=%d ticks", stage, audio, videoPTS-audioPTS)
		}
		if action == "backup" && (source.Starts() != 2 || source.PID() != 0 || source.Snapshot().Retries != 0) {
			t.Fatal("unexpected encoder or retry before restore")
		}
	}
	snapshot := source.Snapshot()
	if snapshot.Retries != 1 || source.Starts() != 4 || source.PID() == 0 || snapshot.VirtualProgram.Pending || gap > time.Second {
		t.Fatalf("restore: retries=%d starts=%d pending=%t gap=%s", snapshot.Retries, source.Starts(), snapshot.VirtualProgram.Pending, gap)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	frames := decodeProgramCodec(t, ff, &pictures, 160, 96, count*3, "hevc")
	for i, frame := range frames {
		level := int(frame[0])
		if i >= count && i < count*2 {
			if level < 230 {
				t.Fatalf("missing standby at picture %d", i)
			}
			continue
		}
		index := i
		if i >= count*2 {
			index = int(resumeMS/100) + i - count*2
		}
		if want := 40 + 4*index; level < want-1 || level > want+1 {
			t.Fatalf("picture %d: luma=%d, expected %d at input frame %d", i, level, want, index)
		}
	}
	t.Logf("decoded %d pictures, retries=%d, starts=%d, max gap=%s", len(frames), snapshot.Retries, source.Starts(), gap)
}

func TestHEVCPrivatePipeBoundsAndTimebase(t *testing.T) {
	// Small Matroska segment with a single cluster. A signed timecode of
	// -20 and +20 ms straddles the 32-bit RTP clock wrap.
	segment := []byte{0x18, 0x53, 0x80, 0x67, 0xff, 0x1f, 0x43, 0xb6, 0x75}
	const base = uint64(1 << 32 / 90)
	stamp := binary.BigEndian.AppendUint64([]byte{0xe7, 0x88}, base)
	video := []byte{0x81, 0xff, 0xec, 0x80}
	for _, typ := range []byte{32, 33, 34, 20} {
		video = append(video, 0, 0, 0, 3, typ<<1, 1, 42)
	}
	block := func(payload []byte) []byte {
		return append([]byte{0xa3, 0x80 | byte(len(payload))}, payload...)
	}
	cluster := func(items ...[]byte) []byte {
		body := bytes.Join(items, nil)
		packet := append(bytes.Clone(segment), 0x80|byte(len(body)))
		return append(packet, body...)
	}
	audio := []byte{0x82, 0, 20, 0x80, 0xd5, 0xd5}
	data := cluster(stamp, block(video), block(audio))
	var got []media.AccessUnit
	err := readHEVC(bytes.NewReader(data), media.CodecG711A, func(unit media.AccessUnit) error {
		got = append(got, unit)
		return nil
	})
	if err != io.EOF || len(got) != 2 || !got[0].DecodableKeyframe() || got[0].Codec != media.CodecH265 ||
		got[0].PTS90k != int64(base-20)*90 || got[1].PTS90k != int64(base+20)*90 || got[1].Codec != media.CodecG711A ||
		got[0].DTS90k != got[0].PTS90k || got[1].DTS90k != got[1].PTS90k || !bytes.Equal(got[1].Payload, audio[4:]) {
		t.Fatalf("invalid private pipe output: %+v, %v", got, err)
	}
	err = readHEVC(bytes.NewReader(data), media.CodecG711A, func(media.AccessUnit) error { return context.Canceled })
	if err != context.Canceled {
		t.Fatalf("subscriber cancellation was lost: %v", err)
	}
	accept := func(media.AccessUnit) error { return nil }
	for i := range len(data) {
		err := readHEVC(bytes.NewReader(data[:i]), media.CodecG711A, accept)
		if err == nil || err == io.EOF {
			t.Fatalf("truncated stream at %d accepted as complete", i)
		}
	}
	if err := readHEVC(bytes.NewReader(data), "", accept); !errors.Is(err, errHEVCStream) {
		t.Fatal("unexpected audio track accepted")
	}
	invalid := map[string][]byte{
		"metadata limit":      {0xec, 0x10, 0x10, 0x00, 0x01},
		"bad ID":              {0},
		"bad width":           {0xe7, 0},
		"fixed segment size":  {0x18, 0x53, 0x80, 0x67, 0x81, 0x00},
		"unbounded cluster":   append(bytes.Clone(segment), 1, 255, 255, 255, 255, 255, 255, 255),
		"timestamp overflow":  cluster(binary.BigEndian.AppendUint64([]byte{0xe7, 0x88}, math.MaxUint64), block(video)),
		"negative PTS":        cluster([]byte{0xe7, 0x81, 0}, block(video)),
		"duplicate timestamp": cluster(stamp, stamp, block(video)),
		"missing timestamp":   cluster(block(video)),
		"missing picture":     cluster(stamp, block(video[:len(video)-7])),
		"missing VPS":         cluster(stamp, block(append(bytes.Clone(video[:4]), video[11:]...))),
		"unflagged IDR":       cluster(stamp, block(append([]byte{0x81, 0, 0, 0}, video[4:]...))),
		"flagged P":           cluster(stamp, block([]byte{0x81, 0, 0, 0x80, 0, 0, 0, 3, 2, 1, 1})),
		"NALU exceeds block":  cluster(stamp, block([]byte{0x81, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 2, 1, 1})),
		"lacing":              cluster(stamp, block([]byte{0x82, 0, 0, 0x82, 0})),
		"unknown track":       cluster(stamp, block([]byte{0x83, 0, 0, 0x80, 0})),
	}
	for name, input := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := readHEVC(bytes.NewReader(input), media.CodecG711A, accept); !errors.Is(err, errHEVCStream) {
				t.Fatalf("unexpected decoder result: %v", err)
			}
		})
	}
	for _, test := range []struct {
		block  []byte
		length uint64
		want   error
	}{{video, media.MaxAccessUnitSize + 1, media.ErrAccessUnitTooLarge}, {audio, 161, errHEVCStream}} {
		reader := bufio.NewReader(bytes.NewReader(test.block))
		if _, err := readHEVCBlock(reader, int64(base), test.length, media.CodecG711A); err != test.want {
			t.Fatalf("oversized encoded packet: %v", err)
		}
	}
}

func TestHEVCMinimumStaticSignal(t *testing.T) {
	ff, _, scratch := liveTestEnvironment(t, false)
	if err := CheckHEVC(); err != nil {
		t.Skip(err)
	}
	s, output, stop := startLiveTestSource(t, config.VirtualSource{
		VideoCodec: "h265", Signal: "solid", Background: "#FFFFFF", Width: 16, Height: 16, FPS: 1, BitrateKbps: 32,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("static subscription rejected")
	}
	defer sub.Stop()
	var stream bytes.Buffer
	for i := range 2 {
		frame := nextLiveFrame(t, ctx, sub)
		unit := *frame.Unit
		frame.Release()
		if unit.Codec != media.CodecH265 || !unit.DecodableKeyframe() || unit.PTS90k != int64(i)*90000 || s.PID() != 0 || s.Starts() != 1 {
			t.Fatalf("1 fps static signal is not reusing a closed GOP: %+v", s.Snapshot())
		}
		stream.Write(unit.AnnexB())
	}
	for _, picture := range decodeProgramCodec(t, ff, &stream, 16, 16, 2, "hevc") {
		lo, hi := byte(255), byte(0)
		for _, value := range picture {
			lo, hi = min(lo, value), max(hi, value)
		}
		if lo < 222 || hi-lo > 10 {
			t.Fatalf("wrong minimum-size signal pixels: luma %d–%d", lo, hi)
		}
	}
	if video := s.Snapshot().Video; video.Profile != 1 || video.Depth != 8 || video.GOP != 1 || !strings.HasPrefix(video.CodecParameter, "hev1.1.") {
		t.Fatalf("1 fps signal did not retain HEVC Main with an IDR every second: %+v", video)
	}
	stop()
	waitForLiveCleanup(t, s, scratch)
}

func TestHEVCAndAVCSharedEncoderCost(t *testing.T) {
	ff, _, scratch := liveTestEnvironment(t, false)
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			format := "h264"
			if codec == "h265" {
				if err := CheckHEVC(); err != nil {
					t.Skip(err)
				}
				format = "hevc"
			}
			const width, height, fps, count = 640, 360, 10, 31
			source, output, stop := startLiveTestSource(t, config.VirtualSource{
				VideoCodec: codec, Signal: "test", FPS: fps, Width: width, Height: height, BitrateKbps: 500,
			})
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			start := time.Now()
			sub, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("video subscription rejected")
			}
			defer sub.Stop()
			var last, first time.Time
			var gap, cpu, initialCPU time.Duration
			var peak float64
			var stream bytes.Buffer
			for n := range count {
				frame := nextLiveFrame(t, ctx, sub)
				u := *frame.Unit
				frame.Release()
				if u.PTS90k != int64(n)*9000 || u.PTS90k != u.DTS90k || n%fps == 0 && !u.DecodableKeyframe() {
					t.Fatalf("invalid PTS or GOP at picture %d", n)
				}
				if n%fps == 0 {
					var rss float64
					cpu, rss = ffmpeginfo.ChildResources(source.PID())
					peak = max(peak, rss)
				}
				if n == 0 {
					initialCPU, first = cpu, u.Received
				} else {
					gap = max(gap, u.Received.Sub(last))
				}
				last = u.Received
				stream.Write(u.AnnexB())
			}
			if source.Starts() != 1 || source.PID() == 0 || gap > 300*time.Millisecond || first.Sub(start) > 2*time.Second {
				t.Fatalf("encoder or pacing: starts %d, first %v, gap %v", source.Starts(), first.Sub(start), gap)
			}
			sub.Stop()
			waitForLiveCleanup(t, source, scratch)
			stop()
			percent := -1.0
			if initialCPU >= 0 && cpu >= initialCPU {
				percent = 100 * (cpu - initialCPU).Seconds() / last.Sub(first).Seconds()
			}
			t.Logf("%d frames, %d Annex B bytes, first %v, max gap %v, FFmpeg CPU %.2f%% of a core, peak sampled RSS %.2f MiB", count, stream.Len(), first.Sub(start), gap, percent, peak)
			frames := decodeProgramCodec(t, ff, &stream, width, height, count, format)
			for i := 1; i < count; i++ {
				if pixelDistance(frames[i], frames[i-1]) < 0.1 {
					t.Fatalf("decoded signal stalled at %d", i)
				}
			}
		})
	}
}
