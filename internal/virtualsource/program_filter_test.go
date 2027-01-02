//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"image/color"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestFileProgramSharedFiltersRefreshAndFailClosed(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	writeProgramRatePicture(t, filepath.Join(directory, "red.png"), color.RGBA{R: 255, A: 255})
	writeProgramRatePicture(t, filepath.Join(directory, "mark.png"), color.White)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=red:s=80x48:r=10",
		"-f", "lavfi", "-i", "sine=frequency=800:sample_rate=8000", "-t", "2", "-threads", "1",
		"-c:v", "libx264", "-c:a", "pcm_alaw", filepath.Join(directory, "red.mkv"))
	const id = "protect"
	for _, test := range []struct {
		codec, format, file string
	}{{"h264", "h264", "red.png"}, {"h265", "hevc", "red.mkv"}} {
		t.Run(test.codec, func(t *testing.T) {
			if test.codec == "h265" {
				if err := CheckHEVC(); err != nil {
					t.Skip(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			spec := config.VirtualSource{Width: 80, Height: 48, FPS: 10, BitrateKbps: 300, VideoCodec: test.codec, Audio: "g711a",
				Playlist: []config.VirtualItem{{File: test.file, DurationMS: 1800, Filter: id,
					Variables: config.ProgramVariables{"label": "HELLO"}}}}
			out := media.NewFanout(32)
			history := media.NewHistoryRing(media.HistoryLimits{MaxFrames: 150, MaxBytes: 1 << 20})
			source := New(config.Source{ID: "local", VirtualSource: &spec, IdleTimeoutSecs: 1, Reconnect: config.ReconnectConfig{
				MinDelay: 100 * time.Millisecond, MaxDelay: 200 * time.Millisecond,
			}}, 7, out, history)
			layers := func(x int) map[string]config.Filter {
				return map[string]config.Filter{id: {ID: id, Mute: true, Layers: []config.FilterLayer{
					{Type: "mask", X: x, Width: 16, Height: 14},
					{Type: "image", File: "mark.png", X: 62, Y: 2, Width: 12, Height: 12},
					{Type: "text", Text: "{{program.label}}", X: 18, Y: 23, Size: 16},
				}}}
			}
			source.SetProgramFilters(spec.Playlist, layers(0))
			done := make(chan error, 1)
			go func() { done <- source.Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Error("channel did not release its worker")
				}
			})
			first, ok := out.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe first viewer")
			}
			defer first.Stop()
			second, ok := out.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe second viewer")
			}
			defer second.Stop()
			var lastPTS int64 = -1
			var frames bytes.Buffer
			var prior time.Time
			var maxGap time.Duration
			take := func(count int) {
				t.Helper()
				for i := 0; i < count; i++ {
					u := nextProgramVideo(t, ctx, first)
					peer := nextProgramVideo(t, ctx, second)
					if u.PTS90k != peer.PTS90k || !bytes.Equal(u.AnnexB(), peer.AnnexB()) || u.PTS90k <= lastPTS || (i == 0 && !u.DecodableKeyframe()) {
						t.Fatalf("invalid shared picture %d: PTS=%d peer=%d previous=%d keyframe=%t", i, u.PTS90k, peer.PTS90k, lastPTS, u.DecodableKeyframe())
					}
					if !prior.IsZero() {
						maxGap = max(maxGap, u.Received.Sub(prior))
					}
					prior, lastPTS = u.Received, u.PTS90k
					frames.Write(u.AnnexB())
				}
			}
			take(3)
			if source.Starts() != 1 {
				t.Fatalf("two viewers started %d encoders", source.Starts())
			}
			generation := history.ReplayContext(ctx)
			old := history.SnapshotAll()
			if len(old) == 0 || test.codec == "h265" && !slices.ContainsFunc(old, func(unit media.AccessUnit) bool {
				return unit.IsAudio() && len(unit.Payload) > 0 && !slices.ContainsFunc(unit.Payload, func(value byte) bool { return value != 0xd5 && value != 0x55 })
			}) {
				t.Fatal("missing history or mute audio")
			}
			source.SetProgramFilters(spec.Playlist, layers(34))
			if generation.Err() == nil {
				t.Fatal("stale history replay generation still active")
			}
			take(3)
			if source.Starts() != 2 {
				t.Fatalf("updated template did not replace only one encoder: %d", source.Starts())
			}
			pictures := decodeProgramCodec(t, ff, &frames, 80, 48, 6, test.format)
			for i, image := range pictures {
				black, red := image[6*80+4], image[6*80+38]
				if i >= 3 {
					black, red = red, black
				}
				letters := 0
				for y := 22; y < 44; y++ {
					for x := 18; x < 75; x++ {
						if image[y*80+x] > 180 {
							letters++
						}
					}
				}
				if black > 32 || red < 68 || red > 100 || image[8*80+67] < 180 || letters < 60 {
					t.Fatalf("incorrect frame %d: mask=%d original=%d watermark=%d text=%d", i, black, red, image[8*80+67], letters)
				}
			}
			source.SetProgramFilters(spec.Playlist, nil)
			select {
			case frame := <-first.C:
				frame.Release()
				t.Fatal("received stale or unfiltered output after the template disappeared")
			case <-time.After(350 * time.Millisecond):
			}
			if history.Stats().Frames != 0 {
				t.Fatal("old video stayed available in the history ring")
			}
			continuousGap := maxGap
			source.SetProgramFilters(spec.Playlist, layers(0))
			frames.Reset()
			take(3)
			for _, frame := range decodeProgramCodec(t, ff, &frames, 80, 48, 3, test.format) {
				if frame[6*80+4] > 32 || frame[6*80+38] < 68 || frame[8*80+67] < 180 {
					t.Fatal("restoring the template did not restore the mask and logo")
				}
			}
			first.Stop()
			second.Stop()
			waitForLiveCleanup(t, source, scratch)
			if continuousGap > time.Second || maxGap > 3*time.Second {
				t.Fatalf("filter replacement took %s, recovery gap %s", continuousGap, maxGap)
			}
			t.Logf("nine decoded pictures, two shared subscribers, longest replacement interval %s, recovery gap %s", continuousGap, maxGap)
		})
	}
}
