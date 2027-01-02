//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// BenchmarkEnhancementProfiles compares the same reordered source in one
// subscriber queue and in the software encoder for each performance preset.
// The encoder fixture uses cold settings for the entire clip. Test the live
// feedback loop separately so its sample timing does not depend on CPU speed.
func BenchmarkEnhancementProfiles(b *testing.B) {
	input := sample(b, media.CodecH264, "1920x1080", 120, 2, 30)
	info, err := inspect(input[0], videoInfo{})
	if err != nil {
		b.Fatal(err)
	}
	b.Run("original_au", func(b *testing.B) {
		origin := media.NewFanout(8)
		sub, ok := origin.SubscribeUnits(b.Context())
		if !ok {
			b.Fatal("subscriber rejected")
		}
		defer sub.Stop()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for _, u := range input {
				if err := origin.PublishUnit(u); err != nil {
					b.Fatal(err)
				}
				select {
				case frame := <-sub.C:
					if frame.Unit == nil || frame.Unit.PTS90k != u.PTS90k || &frame.Unit.NALUs[0][0] != &u.NALUs[0][0] {
						b.Fatal("passthrough must share payload and preserve original time")
					}
					frame.Release()
				default:
					b.Fatal("lost passthrough frame")
				}
			}
		}
		b.StopTimer()
		checkEnhancementMotion(b, input)
	})
	for _, profile := range []struct {
		name     string
		settings config.Enhancement
	}{
		{"analyze", config.Enhancement{Mode: "analyze", SampleSeconds: 2}},
		{"minimal", config.Enhancement{Mode: "auto", Strength: new(60), SampleSeconds: 5}},
		{"balanced", config.Enhancement{Mode: "auto", Strength: new(65), SampleSeconds: 2, Saturation: 3, Denoise: 12}},
		{"high", config.Enhancement{Mode: "auto", Strength: new(70), SampleSeconds: 1, Denoise: 30, Detail: 26, Dehaze: 12, Highlights: 35}},
	} {
		b.Run(profile.name, func(b *testing.B) {
			spec := config.Filter{ID: "quality", Enhancement: &profile.settings}
			chain, err := graph(spec, info, "")
			if err != nil {
				b.Fatal(err)
			}
			var cpu time.Duration
			var rssKiB int64
			b.ResetTimer()
			for range b.N {
				out, meter, process := renderEnhancementGraph(b, spec, info, chain, input, -1, nil)
				b.StopTimer()
				cpu += process.UserTime() + process.SystemTime()
				rssKiB = max(rssKiB, int64(process.SysUsage().(*syscall.Rusage).Maxrss))
				if len(out) != len(input) || meter.Samples != uint64(1+3/profile.settings.Interval()) {
					b.Fatalf("output=%d samples=%d", len(out), meter.Samples)
				}
				for i, frame := range out {
					// FLV rounds the 90 kHz clock to milliseconds.
					delta := frame.PTS90k - int64(i)*3000
					if delta < -90 || delta > 90 || frame.PTS90k != frame.DTS90k {
						b.Fatalf("frame %d PTS %d DTS %d", i, frame.PTS90k, frame.DTS90k)
					}
				}
				checkEnhancementMotion(b, out)
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(cpu)/float64(b.N)/float64(time.Millisecond), "ffmpeg-cpu-ms/op")
			b.ReportMetric(float64(rssKiB)/1024, "ffmpeg-peak-rss-MiB")
			b.ReportMetric(float64(len(input)*b.N)/b.Elapsed().Seconds(), "frames/s")
		})
	}
}

func checkEnhancementMotion(t testing.TB, units []media.AccessUnit) {
	t.Helper()
	var raw bytes.Buffer
	for _, u := range units {
		raw.Write(u.AnnexB())
	}
	cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-xerror", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-filter_threads", "1", "-vf", "scale=64:36", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = &raw
	frames := runCommand(t, cmd)
	const size = 64 * 36
	if len(frames) != len(units)*size {
		t.Fatalf("decoded %d bytes from %d frames", len(frames), len(units))
	}
	for i := size; i < len(frames); i += size {
		if bytes.Equal(frames[i-size:i], frames[i:i+size]) {
			t.Fatalf("frozen frame at %d", i/size)
		}
	}
}

func BenchmarkEnhancementFrameSelection(b *testing.B) {
	const fps = 10
	input := sample(b, media.CodecH264, "1920x1080", 120, 2, 30)
	info, err := inspect(input[0], videoInfo{})
	if err != nil {
		b.Fatal(err)
	}
	spec := config.Filter{ID: "quality", FPS: fps, Enhancement: &config.Enhancement{Mode: "manual", Denoise: 45, Detail: 25, Dehaze: 35},
		Layers: []config.FilterLayer{{Type: "mask", Width: 100, Height: 100}}}
	early, err := graph(spec, info, "")
	if err != nil {
		b.Fatal(err)
	}
	selection := fmt.Sprintf(frameWindowSelect, fps, fps)
	if !strings.Contains(early, selection+",hqdn3d=") || !strings.Contains(early, ",drawbox=") {
		b.Fatal("benchmark requires selection before effects and a following privacy mask")
	}
	late := strings.Replace(strings.Replace(early, selection, "", 1), ",drawbox=", selection+",drawbox=", 1)
	for _, variant := range []struct{ name, graph string }{{"after_effects", late}, {"before_effects", early}} {
		b.Run(variant.name, func(b *testing.B) {
			var cpu time.Duration
			var rssKiB int64
			for range b.N {
				output, meter, process := renderEnhancementGraph(b, spec, info, variant.graph, input, -1, nil)
				if len(output) != 40 || meter.Samples != 2 {
					b.Fatalf("output=%d samples=%d", len(output), meter.Samples)
				}
				cpu += process.UserTime() + process.SystemTime()
				rssKiB = max(rssKiB, int64(process.SysUsage().(*syscall.Rusage).Maxrss))
			}
			b.ReportMetric(float64(cpu)/float64(b.N)/float64(time.Millisecond), "ffmpeg-cpu-ms/op")
			b.ReportMetric(float64(rssKiB)/1024, "ffmpeg-peak-rss-MiB")
		})
	}
}
