//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestMain10Live(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_4K") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_4K=1 to run the 4K Main10 simulation")
	}
	const fps = 25
	units := sample(t, media.CodecH265, "3840x2160", 100, 2, fps)
	var sps h265.SPS
	if sps.Unmarshal(units[0].NALUs[1]) != nil || sps.BitDepthLumaMinus8 != 2 || sps.Width() != 3840 || sps.Height() != 2160 {
		t.Fatal("need a 4K HEVC Main10 sample")
	}
	spec := config.Filter{ID: "browser", Width: 1280, Height: 720, BitrateKbps: 2500, FPS: 25}
	if os.Getenv("STREAMBRIDGE_TEST_NVENC") == "1" {
		spec.Encoder = "h264_nvenc"
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input, output := media.NewFanout(64), media.NewFanout(256)
	input.SetAudioFormat(media.CodecG711U, 8000, 1)
	sub, _ := output.SubscribeUnits(ctx)
	defer sub.Stop()
	done := make(chan struct{})
	var processing Processing
	go func() {
		defer close(done)
		processing.RunLimitedWithClock(ctx, spec, input, output, nil, nil)
	}()
	waitActive(t, input, true)
	audio := bytes.Repeat([]byte{0x57}, 160)
	started := time.Now()
	videoBytes, largest, frames, sounds := 0, 0, 0, 0
	var first, gap, latency time.Duration
	var previous time.Time
	var skew, lastPTS int64
	var video bytes.Buffer
	collect := func() {
		now := time.Now()
		for len(sub.C) > 0 {
			f := <-sub.C
			u := *f.Unit
			f.Release()
			if u.IsAudio() {
				if !bytes.Equal(audio, u.Payload) {
					t.Fatal("audio changed")
				}
				skew = max(skew, lastPTS-u.PTS90k, u.PTS90k-lastPTS)
				sounds++
				continue
			}
			if frames == 0 {
				var avc h264.SPS
				if !u.Random || !u.Discontinuity || avc.Unmarshal(u.NALUs[0]) != nil || avc.Width() != 1280 || avc.Height() != 720 || avc.BitDepthLumaMinus8 != 0 {
					t.Fatal("missing 8-bit AVC 720p IDR")
				}
				first = now.Sub(started)
			} else {
				if u.Discontinuity || u.PTS90k-lastPTS != 90000/fps {
					t.Fatalf("unexpected output discontinuity at %d after %d", u.PTS90k, lastPTS)
				}
				gap = max(gap, now.Sub(previous))
			}
			previous = now
			latency = max(latency, now.Sub(u.Received))
			lastPTS = u.PTS90k
			frames++
			video.Write(u.AnnexB())
		}
	}
	for i, u := range units {
		size := len(u.AnnexB())
		videoBytes += size
		largest = max(largest, size)
		u.Received = time.Now()
		input.PublishUnit(u)
		for j := range 2 {
			pts := units[0].PTS90k + int64(2*i+j)*1800
			input.PublishUnit(media.AccessUnit{Codec: media.CodecG711U, PTS90k: pts, DTS90k: pts, Payload: audio, Received: time.Now()})
			deadline := started.Add(time.Duration(i*2+j+1) * 20 * time.Millisecond)
			for time.Now().Before(deadline) {
				collect()
				time.Sleep(time.Millisecond)
			}
		}
	}
	time.Sleep(100 * time.Millisecond)
	collect()
	cancel()
	<-done
	status := processing.Snapshot()
	startup := status.Startup
	if startup == nil || startup.KeyframeMS == nil || startup.LaunchMS == nil || startup.OutputMS == nil || startup.TotalMS == nil || status.Starts != 1 || status.PID != 0 || status.State != "idle" {
		t.Fatalf("unexpected encoder lifecycle: %+v", status)
	}
	t.Logf("wait %d ms, launch %d ms, output %d ms, total %d ms, peak queue %d frames, dropped video %d", *startup.KeyframeMS, *startup.LaunchMS, *startup.OutputMS, *startup.TotalMS, status.InputQueue.PeakFrames, status.InputQueue.DroppedVideo)
	t.Logf("HEVC 4K Main10 25fps input %.2f Mbps, largest AU %d KiB, live H.264 720p frames %d/%d %.2f Mbps, G.711 %d/200 first %s, max gap %s max latency %s max AV skew %d ms", float64(videoBytes)*8/4e6, largest/1024, frames, len(units), float64(video.Len())*8/4e6, sounds, first, gap, latency, skew/90)
	if frames < 95 || sounds < 185 || skew > 9000 || gap > 500*time.Millisecond {
		t.Fatalf("continuity target missed")
	}
	command := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-threads", "2", "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-f", "framemd5", "pipe:1")
	command.Stdin = &video
	decoded := strings.Split(strings.TrimSpace(string(runCommand(t, command))), "\n")
	distinct := map[string]bool{}
	for _, line := range decoded {
		if !strings.HasPrefix(line, "#") {
			distinct[line[len(line)-32:]] = true
		}
	}
	if len(distinct) != frames {
		t.Fatalf("%d distinct pictures for %d video frames", len(distinct), frames)
	}
}

func TestTextUpdates(t *testing.T) {
	units := sample(t, media.CodecH264, "320x192", 30, 0, 30)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	spec := config.Filter{ID: "live", Layers: []config.FilterLayer{{Type: "mask", Width: 320, Height: 192}, {Type: "text", File: "event.txt", Size: 48}}}
	if err := Check(spec); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input, output := media.NewFanout(64), media.NewFanout(64)
	sub, _ := output.SubscribeUnits(ctx)
	defer sub.Stop()
	done := make(chan struct{})
	go func() { defer close(done); Run(ctx, spec, input, output) }()
	waitActive(t, input, true)
	for i, u := range units {
		if i == 8 {
			if err := os.WriteFile(filepath.Join(dir, "event.txt"), []byte("TEXT : %{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		input.PublishUnit(u)
		time.Sleep(25 * time.Millisecond)
	}
	var raw bytes.Buffer
	var n int
	for len(sub.C) > 0 {
		u := nextUnit(t, sub)
		if n > 0 && (u.Random || u.Discontinuity) {
			t.Fatal("dynamic overlay restarted output")
		}
		n++
		raw.Write(u.AnnexB())
	}
	cancel()
	<-done
	if n < 25 {
		t.Fatalf("expected continuous updates, got %d pictures", n)
	}
	command := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-threads", "2", "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	command.Stdin = &raw
	frames := runCommand(t, command)
	const size = 320 * 192
	if len(frames) != n*size {
		t.Fatal("decode failed")
	}
	white := func(frame []byte) int {
		count := 0
		for _, v := range frame {
			if v > 200 {
				count++
			}
		}
		return count
	}
	if white(frames[:size]) != 0 || white(frames[len(frames)-size:]) < 20 {
		t.Fatal("text update was not displayed")
	}
}

func TestFilterValidation(t *testing.T) {
	bad := []config.Filter{
		{ID: "x", Encoder: "-f"}, {ID: "x", Width: 55}, {ID: "x", PlaceholderSeconds: -1},
		{ID: "x", Layers: []config.FilterLayer{{Type: "mask"}}},
		{ID: "x", Layers: []config.FilterLayer{{Type: "mask", Width: 16, Height: 16, Color: "#FF0:00"}}},
		{ID: "x", Layers: []config.FilterLayer{{Type: "image", File: "../test.png"}}},
		{ID: "x", Layers: []config.FilterLayer{{Type: "text", File: "http://example.com/text.txt"}}},
		{ID: "x", Layers: []config.FilterLayer{{Type: "text", Text: "hi", File: "event.txt"}}},
	}
	for i, spec := range bad {
		if config.ValidateFilter(spec) == nil {
			t.Fatalf("invalid filter %d accepted", i)
		}
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", "./local-executable")
	if Check(config.Filter{ID: "test"}) == nil {
		t.Fatal("accepted relative executable")
	}
	spec := config.Filter{ID: "test", Encoder: "h264_nvenc", Layers: []config.FilterLayer{{Type: "text", Text: "USER-TEXT"}}}
	info := videoInfo{codec: media.CodecH265, width: 3840, height: 2160}
	g, err := graph(spec, info, "")
	if err != nil {
		t.Fatal(err)
	}
	params, err := arguments(spec, info, g)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(params, " ")
	for _, s := range []string{"-hwaccel cuda", "-bf 0", "-zerolatency 1", "-tune ull", "-c:v h264_nvenc", "-delay 0"} {
		if !strings.Contains(args, s) {
			t.Fatalf("missing %s", s)
		}
	}
	if strings.Contains(args, "USER-TEXT") {
		t.Fatal("literal text exposed in child arguments")
	}
	var log errorLog
	fmt.Fprintln(&log, "bad USER-TEXT and file name")
	if strings.Contains(log.reason(), "USER-TEXT") {
		t.Fatal("diagnostics exposed user text")
	}
}
