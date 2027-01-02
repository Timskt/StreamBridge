//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestProgramSignalsWithoutAssets(t *testing.T) {
	ff, _, scratch := liveTestEnvironment(t, false)
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	for _, kind := range []string{"solid", "bars", "test"} {
		t.Run(kind, func(t *testing.T) {
			spec := config.VirtualSource{Signal: kind, FPS: 13, BitrateKbps: 400, Width: 160, Height: 96, Audio: "g711u"}
			if kind == "solid" {
				spec.Background = "#FF0000"
			}
			source, output, stop := startLiveTestSource(t, spec)
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			sub, ok := output.ReserveUnits(ctx)
			if !ok || source.PID() != 0 || source.Starts() != 0 {
				t.Fatal("reserved subscription consumed an encoder")
			}
			defer sub.Stop()
			sub.Start()
			var stream bytes.Buffer
			var last time.Time
			var gap time.Duration
			var audio, video int
			for video < 2*spec.FPS+1 {
				frame := nextLiveFrame(t, ctx, sub)
				unit := *frame.Unit
				frame.Release()
				if !unit.IsVideo() {
					if unit.Codec != media.CodecG711U || unit.PTS90k != int64(audio)*1800 || !allBytesEqual(unit.Payload) || unit.Payload[0] != 0xff {
						t.Fatalf("invalid silent PCMU packet %d at %d", audio, unit.PTS90k)
					}
					audio++
					continue
				}
				if video%spec.FPS == 0 && (!unit.Random || len(unit.NALUs) < 3 || unit.NALUs[0][0]&31 != 7 || unit.NALUs[1][0]&31 != 8) {
					t.Fatalf("signal frame %d lacks a self-contained IDR", video)
				}
				if delta := unit.PTS90k - int64(video)*90000/int64(spec.FPS); delta < -90 || delta > 90 {
					t.Fatalf("signal frame %d timestamp drift %d", video, delta)
				}
				if !last.IsZero() {
					gap = max(gap, unit.Received.Sub(last))
				}
				last = unit.Received
				stream.Write(unit.AnnexB())
				video++
			}
			if gap > 300*time.Millisecond || audio < 99 || audio > 101 || source.Starts() != 1 || (kind == "test") != (source.PID() != 0) {
				t.Fatalf("signal pacing or child lifetime: gap %v, audio %d, state %+v", gap, audio, source.Snapshot().VirtualProgram)
			}
			frames := decodeProgram(t, ff, &stream, spec.Width, spec.Height, video)
			for i, pixels := range frames {
				switch kind {
				case "solid":
					if pixels[0] < 78 || pixels[0] > 84 || !allBytesEqual(pixels) {
						t.Fatalf("signal is not solid red at %d", i)
					}
				case "bars":
					if pixels[5] < 160 || pixels[140] > 70 || pixelDistance(pixels, frames[0]) > 1 {
						t.Fatalf("SMPTE signal invalid at %d", i)
					}
				case "test":
					if i > 0 && pixelDistance(frames[i-1], pixels) < 0.2 {
						t.Fatalf("test signal stalled at frame %d", i)
					}
				}
			}
			t.Logf("%s decoded %d pictures, %d silent PCMU, max gap %v, encoder active %t", kind, video, audio, gap, source.PID() != 0)
			if _, err := source.Command(ProgramCommand{Action: "restart"}); err != nil {
				t.Fatal(err)
			}
			for {
				frame := nextLiveFrame(t, ctx, sub)
				u := *frame.Unit
				frame.Release()
				if u.IsVideo() && u.Discontinuity {
					if !u.DecodableKeyframe() || u.PTS90k <= 180000 || source.Starts() != 2 {
						t.Fatal("signal restart missed the new IDR or reset output timestamps")
					}
					break
				}
			}
			stop()
			waitForLiveCleanup(t, source, scratch)
		})
	}
}
