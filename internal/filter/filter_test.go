//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func ffmpeg(t testing.TB) string {
	t.Helper()
	t.Setenv("STREAMBRIDGE_FFMPEG", "")
	path, err := executable()
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	return path
}

func runCommand(t testing.TB, cmd *exec.Cmd) []byte {
	t.Helper()
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	if err != nil {
		if strings.Contains(diagnostic.String(), "Unknown encoder") || strings.Contains(diagnostic.String(), "No such filter") {
			t.Skipf("FFmpeg lacks optional test component: %s", diagnostic.String())
		}
		t.Fatalf("%v: %v: %s", cmd.Args, err, diagnostic.String())
	}
	return out
}

// Produce a synthetic sample with access-unit delimiters. Extract the actual
// presentation and decode timestamps so reordered input is tested end to end.
func sample(t testing.TB, codec media.Codec, size string, frames, bframes, fps int) []media.AccessUnit {
	t.Helper()
	return sampleRate(t, codec, size, frames, bframes, fps, fmt.Sprint(fps))
}

func sampleRate(t testing.TB, codec media.Codec, size string, frames, bframes, gop int, rate string) []media.AccessUnit {
	t.Helper()
	ff := ffmpeg(t)
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	name, encoder, params := "h264", "libx264", "-x264-params"
	extra := ""
	if codec == media.CodecH265 {
		name, encoder, params = "hevc", "libx265", "-x265-params"
		extra = ":pools=2:frame-threads=1:log-level=error"
	}
	pixelFormat := "yuv420p"
	if codec == media.CodecH265 && size == "3840x2160" {
		pixelFormat = "yuv420p10le"
	}
	ts := runCommand(t, exec.CommandContext(ctx, ff, "-loglevel", "error", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%s:rate=%s", size, rate),
		"-frames:v", fmt.Sprint(frames), "-pix_fmt", pixelFormat, "-c:v", encoder, "-threads", "2", "-preset", "ultrafast", "-g", fmt.Sprint(gop), "-bf", fmt.Sprint(bframes),
		params, "aud=1:repeat-headers=1:scenecut=0"+extra, "-f", "mpegts", "pipe:1"))
	getTS := func(program string, args ...string) []byte {
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Stdin = bytes.NewReader(ts)
		return runCommand(t, cmd)
	}
	var meta struct{ Packets []struct{ PTS, DTS int64 } }
	if err := json.Unmarshal(getTS(probe, "-loglevel", "error", "-f", "mpegts", "-show_entries", "packet=pts,dts", "-of", "json", "pipe:0"), &meta); err != nil {
		t.Fatal(err)
	}
	raw := getTS(ff, "-loglevel", "error", "-f", "mpegts", "-i", "pipe:0", "-c:v", "copy", "-f", name, "pipe:1")
	var units []media.AccessUnit
	for len(raw) > 0 {
		var aud byte = 9
		if codec == media.CodecH265 {
			aud = 70
		}
		n := bytes.Index(raw[4:], []byte{0, 0, 0, 1, aud})
		if n < 0 {
			n = len(raw)
		} else {
			n += 4
		}
		var nalus h264.AnnexB
		if err := nalus.Unmarshal(raw[:n]); err != nil {
			t.Fatal(err)
		}
		raw = raw[n:]
		if len(units) >= len(meta.Packets) {
			t.Fatal("unexpected picture count")
		}
		pkt := meta.Packets[len(units)]
		u := media.AccessUnit{Codec: codec, PTS90k: pkt.PTS + 1<<33, DTS90k: pkt.DTS + 1<<33}
		for _, nalu := range nalus {
			if nalu[0] == aud {
				continue
			}
			u.NALUs = append(u.NALUs, nalu)
			if codec == media.CodecH265 {
				kind := nalu[0] >> 1 & 63
				u.Random = u.Random || (kind >= 16 && kind <= 21)
			} else {
				u.Random = u.Random || nalu[0]&31 == 5
			}
		}
		units = append(units, u)
	}
	if len(units) != frames {
		t.Fatalf("got %d input frames, want %d", len(units), frames)
	}
	return units
}

func applyFilter(t testing.TB, spec config.Filter, units []media.AccessUnit, phaseOffset ...int64) []media.AccessUnit {
	t.Helper()
	return applyFilterClock(t, spec, units, "", phaseOffset...)
}

func applyFilterClock(t testing.TB, spec config.Filter, units []media.AccessUnit, clock string, phaseOffset ...int64) []media.AccessUnit {
	t.Helper()
	ff := ffmpeg(t)
	info, err := inspect(units[0], videoInfo{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := prepareAssets(t.Context(), spec, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	offset := int64(0)
	if len(phaseOffset) > 0 {
		offset = phaseOffset[0]
	}
	chain, err := composeLiveGraph(spec, info, a.font, offset, clock != "", a)
	if clock != "" {
		chain = strings.Replace(chain, "time(0)", clock, 1)
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	args, err := arguments(spec, info, chain)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, ff, args...)
	cmd.Dir, cmd.Env = a.dir, childEnv()
	mux, err := media.NewDecoderMuxer(info.codec, info.width, info.height)
	if err != nil {
		t.Fatal(err)
	}
	var input bytes.Buffer
	for _, u := range units {
		u.PTS90k -= units[0].DTS90k
		u.DTS90k -= units[0].DTS90k
		if err := mux.WriteUnit(&input, u); err != nil {
			t.Fatal(err)
		}
	}
	cmd.Stdin = &input
	data := runCommand(t, cmd)
	var result []media.AccessUnit
	err = readVideo(bytes.NewReader(data), func(u media.AccessUnit) error {
		result = append(result, u)
		return nil
	})
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return result
}

func TestFilterPreservesNominalFrameRate(t *testing.T) {
	for _, tc := range []struct {
		codec media.Codec
		rate  string
		step  int64
	}{
		{media.CodecH264, "10", 9000},
		{media.CodecH264, "30000/1001", 3003},
		{media.CodecH265, "10", 9000},
	} {
		t.Run(string(tc.codec)+"_"+tc.rate, func(t *testing.T) {
			in := sampleRate(t, tc.codec, "320x180", 16, 0, 10, tc.rate)
			spec := config.Filter{ID: "panel", GOP: 5, Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 32}}}
			out := applyFilter(t, spec, in)
			if len(out) != len(in) {
				t.Fatalf("filtered %d of %d pictures", len(out), len(in))
			}
			for i, u := range out {
				// The filter muxer has millisecond precision.
				if delta := u.PTS90k - int64(i)*tc.step; delta <= -90 || delta >= 90 || u.DTS90k != u.PTS90k {
					t.Fatalf("picture %d: PTS=%d DTS=%d", i, u.PTS90k, u.DTS90k)
				}
				if u.Random {
					info, err := inspect(u, videoInfo{})
					if math.Abs(info.fps-90000/float64(tc.step)) > 1e-6 || err != nil {
						t.Fatalf("picture %d: SPS rate %g, want %s fps, err=%v", i, info.fps, tc.rate, err)
					}
				}
			}
		})
	}
}

func TestHEVCFilter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	var logo bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(0, 0, color.White)
	if err := png.Encode(&logo, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), logo.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	spec := config.Filter{ID: "browser", Width: 160, Height: 96, FPS: 10, GOP: 5, Layers: []config.FilterLayer{
		{Type: "crop", Width: 300, Height: 200}, {Type: "hflip"}, {Type: "vflip"}, {Type: "rotate", Angle: 90},
		{Type: "eq", Brightness: 0.1, Contrast: 0.3, Saturation: -0.2}, {Type: "denoise"}, {Type: "dehaze"}, {Type: "sharpen"},
		{Type: "image", File: "logo.png", Width: 20}, {Type: "text", Text: "测试';,[]:%{pts}"}, {Type: "clock", Y: 30},
		{Type: "text", File: "event.txt", Y: 80}, {Type: "mosaic", X: 80, Y: 60, Width: 64, Height: 48}, {Type: "blur", Width: 30, Height: 20},
		{Type: "box", X: 32, Y: 20, Width: 64, Height: 64, Color: "#00ff00"}, {Type: "mask", X: 50, Y: 100, Width: 100, Height: 150},
	}}
	ff := ffmpeg(t)
	if err := Check(spec); err != nil {
		t.Fatal(err)
	}
	in := sample(t, media.CodecH265, "320x240", 30, 2, 20)
	out := applyFilter(t, spec, in)
	if len(out) != 15 {
		t.Fatalf("output pictures=%d", len(out))
	}
	var video bytes.Buffer
	for i, u := range out {
		if u.PTS90k != u.DTS90k || u.PTS90k != int64(i)*9000 || u.Random != (i%5 == 0) {
			t.Fatalf("bad frame %d: pts=%d dts=%d IDR=%v", i, u.PTS90k, u.DTS90k, u.Random)
		}
		if u.Random {
			info, err := inspect(u, videoInfo{})
			var avc h264.SPS
			if avc.Unmarshal(u.NALUs[0]) != nil || avc.FPS() != 10 {
				t.Fatalf("expected 10 fps SPS, got %.2f fps", avc.FPS())
			}
			if err != nil || info.width != 160 || info.height != 96 || u.NALUs[1][0]&31 != 8 {
				t.Fatalf("missing output SPS/PPS or wrong size: %+v %v", info, err)
			}
		}
		video.Write(u.AnnexB())
	}
	cmd := exec.CommandContext(t.Context(), ff, "-loglevel", "error", "-threads", "2", "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = &video
	luma := runCommand(t, cmd)
	const frameSize = 160 * 96
	if len(luma) != len(out)*frameSize {
		t.Fatalf("decoded %d frames", len(luma)/frameSize)
	}
	for i := range out {
		if value := luma[i*frameSize+50*160+80]; value > 20 {
			t.Fatalf("mask failed on frame %d, luma=%d", i, value)
		}
		if i > 0 && bytes.Equal(luma[(i-1)*frameSize:i*frameSize], luma[i*frameSize:(i+1)*frameSize]) {
			t.Fatalf("frozen frame %d", i)
		}
	}
}

// Drive the actual select filter with deterministic wall time. During the
// first second processing takes 60 ms per 40 ms picture. It then catches up.
func TestAdaptiveSelectRecovers(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		units := sample(t, codec, "192x128", 80, 2, 25)
		spec := config.Filter{ID: "adaptive", Layers: []config.FilterLayer{{Type: "mask", Width: 40, Height: 40}}}
		result := applyFilterClock(t, spec, units, "if(lt(t,1),1.5*t,1.5+0.5*(t-1))")
		if len(result) >= len(units) || len(result) < 40 || !result[0].Random {
			t.Fatalf("%v: unexpected frame count %d", codec, len(result))
		}
		pixels := decodePictures(t, result, 192, 128)
		var maxGap int64
		for i, u := range result {
			checkPixel(t, pixels[i*192*128*3/2:], 192, 12, 12, 16)
			if i == 0 {
				continue
			}
			gap := u.PTS90k - result[i-1].PTS90k
			maxGap = max(maxGap, gap)
			if gap <= 0 || gap > 14500 || (i > len(result)-20 && gap != 3600) {
				t.Fatalf("%v frame %d: PTS gap %d", codec, i, gap)
			}
		}
		t.Logf("%v %d/%d frames, max gap %d ticks, last 19 gaps 40 ms", codec, len(result), len(units), maxGap)
	}
}
