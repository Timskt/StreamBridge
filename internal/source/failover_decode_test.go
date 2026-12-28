package source

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/media"
)

func movingFixtureVideo(t *testing.T, ffmpeg, size string) [][][]byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=30",
		"-frames:v", "24", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-g", "12", "-bf", "0",
		"-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Fatalf("generate moving H.264 test pattern: %v", err)
	}
	var units [][][]byte
	for len(data) > 0 {
		next := bytes.Index(data[4:], []byte{0, 0, 0, 1, 9})
		if next == -1 {
			next = len(data)
		} else {
			next += 4
		}
		var au h264.AnnexB
		if err := au.Unmarshal(data[:next]); err != nil {
			t.Fatal(err)
		}
		units = append(units, au)
		data = data[next:]
	}
	if len(units) != 24 {
		t.Fatalf("generated %d access units, want 24", len(units))
	}
	return units
}

func checkMovingPS(t *testing.T, ffmpeg string, ps []byte, pixels, frames int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-threads", "1", "-f", "mpeg", "-i", "pipe:0",
		"-map", "0:v:0", "-vsync", "0", "-threads", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = bytes.NewReader(ps)
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("decode PS: %v", err)
	}
	if len(data) != frames*pixels {
		t.Fatalf("decoded %d bytes, expected %d frames of %d pixels", len(data), frames, pixels)
	}
	for i := 1; i < frames; i++ {
		if bytes.Equal(data[(i-1)*pixels:i*pixels], data[i*pixels:(i+1)*pixels]) {
			t.Fatalf("frozen pixels at frame %d", i)
		}
	}
}

func TestRTSPFailbackDecodesChangingVideoAtDifferentResolutions(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("local FFmpeg required for decoded pixel verification")
	}
	primaryURL, primary := startRTSPFixture(t)
	backupURL, backup := startRTSPFixture(t)
	primary.units = movingFixtureVideo(t, ffmpeg, "320x180")
	backup.units = movingFixtureVideo(t, ffmpeg, "160x96")
	primary.describes.Store(false)
	source := &RTSPSource{URL: primaryURL, BackupURL: backupURL, Transport: "tcp", Fanout: media.NewFanout(32),
		PrimaryProbeInterval: 95 * time.Millisecond, MinDelay: time.Millisecond, MaxDelay: 20 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	sub := source.Fanout.Subscribe(ctx)
	defer sub.Stop()
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("source stopped with %v", err)
		}
	}()

	var streams [2]bytes.Buffer
	var counts [2]int
	segment := -1
	var lastPTS, lastDTS uint32
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for counts[1] < 12 {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for decoded failback, segment frames=%v", counts)
		case frame := <-sub.C:
			if !frame.Marker {
				frame.Release()
				continue
			}
			if frame.Discontinuity {
				segment++
			}
			if segment < 0 || segment >= len(streams) || counts[segment] == 0 && !frame.Random {
				frame.Release()
				t.Fatalf("missing random access boundary or repeated disconnection: segment=%d", segment)
			}
			if counts[0] > 0 && (frame.Timestamp90k <= lastPTS || frame.DecodeTime90k <= lastDTS) {
				frame.Release()
				t.Fatal("video PTS/DTS moved backward across resolution change")
			}
			lastPTS, lastDTS = frame.Timestamp90k, frame.DecodeTime90k
			counts[segment]++
			streams[segment].Write(frame.Payload)
			frame.Release()
			if segment == 0 && counts[0] == 8 {
				primary.describes.Store(true)
			}
		}
	}
	cancel()
	stats := source.Snapshot()
	if stats.Video.Width != 320 || stats.Video.Height != 180 || stats.MaxInputGapMS > 500 || primary.plays.Load() != 1 || backup.plays.Load() != 1 {
		t.Fatalf("unexpected primary format, repeated PLAY or excessive input gap: %+v", stats)
	}
	checkMovingPS(t, ffmpeg, streams[0].Bytes(), 160*96, counts[0])
	checkMovingPS(t, ffmpeg, streams[1].Bytes(), 320*180, counts[1])
	t.Logf("PS decode: 160x96=%d frames 320x180=%d frames max input gap=%d ms", counts[0], counts[1], stats.MaxInputGapMS)
}
