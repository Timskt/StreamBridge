//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

const chartW, chartH = 192, 128

// Four distinct luma levels, a low-contrast noisy patch and a checkerboard
// make orientation, clipping, blur and enhancement measurable after encoding.
func chart(t *testing.T) []media.AccessUnit {
	t.Helper()
	const size = chartW * chartH
	data := make([]byte, size*3/2)
	for y := range chartH {
		for x := range chartW {
			v := []byte{48, 88, 160, 208}[y/64*2+x/96]
			if x >= 64 && x < 128 && y >= 32 && y < 96 {
				v = 90 + 60*byte((x/4+y/4)%2)
			}
			if x < 48 && y < 48 {
				v += byte((x + y) % 3)
			}
			data[y*chartW+x] = v
		}
	}
	for i := size; i < len(data); i++ {
		data[i] = 128
	}
	for y := range 16 {
		for x := range 16 {
			data[size+y*(chartW/2)+x] = 178
		}
	}
	cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", "192x128", "-r", "10", "-i", "pipe:0",
		"-an", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-qp", "1", "-bf", "0", "-g", "4",
		"-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1")
	cmd.Stdin = bytes.NewReader(bytes.Repeat(data, 4))
	var frames []media.AccessUnit
	err := readVideo(bytes.NewReader(runCommand(t, cmd)), func(u media.AccessUnit) error {
		frames = append(frames, u)
		return nil
	})
	if !errors.Is(err, io.EOF) || len(frames) != 4 {
		t.Fatalf("test chart: %d frames, %v", len(frames), err)
	}
	return frames
}

func decodePictures(t *testing.T, units []media.AccessUnit, width, height int) []byte {
	t.Helper()
	var raw bytes.Buffer
	for _, u := range units {
		raw.Write(u.AnnexB())
	}
	cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-xerror", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = &raw
	pixels := runCommand(t, cmd)
	if len(units) == 0 || len(pixels) != len(units)*width*height*3/2 {
		t.Fatalf("decoded %d bytes for %d %dx%d pictures", len(pixels), len(units), width, height)
	}
	return pixels
}

func checkPixel(t *testing.T, pixels []byte, stride, x, y, expected int) {
	t.Helper()
	got := int(pixels[y*stride+x])
	if got < expected-6 || got > expected+6 {
		t.Errorf("pixel (%d,%d) = %d, want %d ±6", x, y, got, expected)
	}
}

func contrast(pixels []byte, region image.Rectangle) int {
	var total int
	for y := region.Min.Y; y < region.Max.Y; y++ {
		for x := region.Min.X; x < region.Max.X-1; x++ {
			i := y*chartW + x
			total += int(math.Abs(float64(pixels[i]) - float64(pixels[i+1])))
		}
	}
	return total
}

func TestLayerVisuals(t *testing.T) {
	units := chart(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	logo := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	for y := range 24 {
		for x := range 32 {
			if x < 16 {
				logo.SetNRGBA(x, y, color.NRGBA{A: 255})
			}
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, logo); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), encoded.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	render := func(t *testing.T, width, height int, layers ...config.FilterLayer) []byte {
		t.Helper()
		spec := config.Filter{ID: "chart", Layers: layers}
		if err := Check(spec); err != nil {
			t.Fatal(err)
		}
		out := applyFilter(t, spec, units)
		if len(out) != len(units) || !out[0].Random {
			t.Fatalf("got %d pictures", len(out))
		}
		for i, u := range out {
			if u.PTS90k != int64(i)*9000 || u.DTS90k != u.PTS90k {
				t.Fatalf("picture %d timestamps %d/%d", i, u.PTS90k, u.DTS90k)
			}
		}
		pixels := decodePictures(t, out, width, height)
		return pixels[len(pixels)-width*height*3/2:]
	}
	base := render(t, chartW, chartH)
	for _, tc := range []struct {
		name                          string
		layer                         config.FilterLayer
		width, height, tl, tr, bl, br int
	}{
		{"resize", config.FilterLayer{Type: "resize", Width: 96, Height: 64}, 96, 64, 48, 88, 160, 208},
		{"hflip", config.FilterLayer{Type: "hflip"}, 192, 128, 88, 48, 208, 160},
		{"vflip", config.FilterLayer{Type: "vflip"}, 192, 128, 160, 208, 48, 88},
		{"rotate90", config.FilterLayer{Type: "rotate", Angle: 90}, 128, 192, 160, 48, 208, 88},
		{"rotate180", config.FilterLayer{Type: "rotate", Angle: 180}, 192, 128, 208, 160, 88, 48},
		{"rotate270", config.FilterLayer{Type: "rotate", Angle: 270}, 128, 192, 88, 208, 48, 160},
		{"crop", config.FilterLayer{Type: "crop", XPercent: new(100.0), YPercent: new(100.0), Anchor: "bottom-right", Width: 48, Height: 48}, 48, 48, 208, 208, 208, 208},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := render(t, tc.width, tc.height, tc.layer)
			checkPixel(t, p, tc.width, 8, 8, tc.tl)
			checkPixel(t, p, tc.width, tc.width-8, 8, tc.tr)
			checkPixel(t, p, tc.width, 8, tc.height-8, tc.bl)
			checkPixel(t, p, tc.width, tc.width-8, tc.height-8, tc.br)
		})
	}
	t.Run("resize-mask", func(t *testing.T) {
		resize := config.FilterLayer{Type: "resize", Width: 96, Height: 64}
		mask := config.FilterLayer{Type: "mask", XPercent: new(100.0), YPercent: new(100.0), Anchor: "bottom-right", Width: 24, Height: 24}
		p := render(t, 96, 64, resize, mask)
		checkPixel(t, p, 96, 88, 56, 16)
		checkPixel(t, p, 96, 8, 56, 160)
		resize.Disabled = true
		p = render(t, chartW, chartH, resize, mask)
		checkPixel(t, p, chartW, chartW-8, chartH-8, 16)
	})
	t.Run("mask", func(t *testing.T) {
		p := render(t, 128, 192, config.FilterLayer{Type: "rotate", Angle: 90}, config.FilterLayer{Type: "mask", XPercent: new(50.0), YPercent: new(50.0), Anchor: "center", Width: 32, Height: 32})
		checkPixel(t, p, 128, 64, 96, 16)
		// Source (96,87) rotates to (40,96), outside the mask.
		checkPixel(t, p, 128, 40, 96, 150)
	})
	t.Run("full-frame privacy mask", func(t *testing.T) {
		p := render(t, 128, 192, config.FilterLayer{Type: "rotate", Angle: 90}, config.FilterLayer{Type: "mask", FullFrame: true})
		for i, value := range p[:128*192] {
			if value > 28 {
				t.Fatalf("full-frame mask left source visible at pixel %d: luma=%d", i, value)
			}
		}
	})
	t.Run("box", func(t *testing.T) {
		p := render(t, chartW, chartH, config.FilterLayer{Type: "box", X: 144, Y: 80, Width: 40, Height: 40, Size: 8, Color: "#000000", Opacity: new(0.5)})
		checkPixel(t, p, chartW, 148, 84, 112)
		checkPixel(t, p, chartW, 164, 100, 208)
	})
	t.Run("image", func(t *testing.T) {
		p := render(t, chartW, chartH, config.FilterLayer{Type: "image", File: "logo.png", XPercent: new(100.0), YPercent: new(100.0), Anchor: "bottom-right", Opacity: new(0.5)})
		checkPixel(t, p, chartW, 168, 116, 112)
		checkPixel(t, p, chartW, 184, 116, 208)
	})
	for _, kind := range []string{"text", "clock"} {
		t.Run(kind, func(t *testing.T) {
			l := config.FilterLayer{Type: kind, Size: 14, Anchor: "center", XPercent: new(50.0), YPercent: new(50.0), Opacity: new(0.5)}
			if kind == "text" {
				l.Text = "STREAM"
			}
			p := render(t, chartW, chartH, config.FilterLayer{Type: "mask", Width: chartW, Height: chartH}, l)
			lit := 0
			for i, y := range p[:chartW*chartH] {
				if y > 50 {
					lit++
					if i/chartW < 48 || i/chartW > 80 || y > 144 {
						t.Fatalf("unexpected position or alpha: y=%d luma=%d", i/chartW, y)
					}
				}
			}
			if lit < 24 {
				t.Fatalf("text missing, lit pixels=%d", lit)
			}
		})
	}
	t.Run("zero-opacity", func(t *testing.T) {
		p := render(t, chartW, chartH, config.FilterLayer{Type: "mask", Width: chartW, Height: chartH}, config.FilterLayer{Type: "text", Text: "hidden", Opacity: new(0.0)}, config.FilterLayer{Type: "box", Width: 80, Height: 48, Color: "#FFFFFF", Opacity: new(0.0)})
		for _, y := range p[:chartW*chartH] {
			if y > 24 {
				t.Fatal("zero-opacity layer is visible")
			}
		}
	})
	for _, kind := range []string{"blur", "mosaic", "sharpen", "denoise", "dehaze"} {
		t.Run(kind, func(t *testing.T) {
			layer := config.FilterLayer{Type: kind}
			area := image.Rect(72, 40, 120, 88)
			if kind == "blur" || kind == "mosaic" {
				layer.Anchor, layer.XPercent, layer.YPercent = "center", new(50.0), new(50.0)
				layer.Width, layer.Height, layer.Size = 64, 64, 8
			}
			if kind == "denoise" {
				area = image.Rect(4, 4, 44, 44)
			}
			p := render(t, chartW, chartH, layer)
			from, to := contrast(base, area), contrast(p, area)
			t.Logf("local contrast %d -> %d", from, to)
			if kind == "sharpen" || kind == "dehaze" {
				if to <= from*11/10 {
					t.Fatal("expected sharper edges")
				}
			} else if to >= from*9/10 {
				t.Fatal("expected smoother region")
			}
			if kind == "blur" || kind == "mosaic" {
				checkPixel(t, p, chartW, 160, 104, 208)
			}
		})
	}
	t.Run("eq", func(t *testing.T) {
		p := render(t, chartW, chartH, config.FilterLayer{Type: "eq", Brightness: 0.1, Contrast: -0.5, Saturation: -1})
		checkPixel(t, p, chartW, 8, 8, 112)
		checkPixel(t, p, chartW, 172, 104, 192)
		checkPixel(t, p[chartW*chartH:], chartW/2, 8, 8, 128)
	})
}

func TestLayerValidation(t *testing.T) {
	var spec config.Filter
	if err := yaml.Unmarshal([]byte(`id: chart
layers:
  - {type: text, text: 测试, opacity: 0, x_percent: 0, y_percent: 76.5, anchor: left, font: cjk.ttc}
  - {type: mask, width: 32, height: 16, opacity: 1}
  - {type: mask, full_frame: true}
`), &spec); err != nil {
		t.Fatal(err)
	}
	if err := config.ValidateFilter(spec); err != nil {
		t.Fatal(err)
	}
	if !spec.Layers[2].FullFrame {
		t.Fatal("full_frame YAML field was not retained")
	}
	if l := spec.Layers[0]; l.Opacity == nil || *l.Opacity != 0 || l.XPercent == nil || *l.XPercent != 0 || *l.YPercent != 76.5 {
		t.Fatal("zero or fractional value lost")
	}
	for i, bad := range []config.FilterLayer{
		{Type: "mask", Width: 32, Height: 16, Opacity: new(0.99)},
		{Type: "mask", FullFrame: true, Width: 32, Height: 16},
		{Type: "mask", FullFrame: true, X: 1},
		{Type: "box", FullFrame: true},
		{Type: "clock", Opacity: new(math.NaN())}, {Type: "clock", Opacity: new(1.1)}, {Type: "clock", Opacity: new(-0.1)},
		{Type: "clock", X: 1, XPercent: new(1.0)}, {Type: "clock", YPercent: new(101.0)}, {Type: "clock", Anchor: "invalid"},
		{Type: "clock", Font: "../cjk.ttf"}, {Type: "clock", Font: "a.txt"}, {Type: "hflip", Font: "a.ttc"},
		{Type: "clock", Font: "a'unsafe.ttf"}, {Type: "vflip", XPercent: new(1.0)}, {Type: "dehaze", Opacity: new(1.0)},
	} {
		if config.ValidateFilter(config.Filter{ID: "invalid", Layers: []config.FilterLayer{bad}}) == nil {
			t.Errorf("accepted invalid layer %d", i)
		}
	}
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	font := filepath.Join(dir, "cjk.ttc")
	if err := os.WriteFile(font, []byte("ttcf malformed font directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAssets(t.Context(), spec, true); err == nil {
		t.Fatal("invalid font accepted")
	}
	if err := os.Truncate(font, 32<<20+1); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAssets(t.Context(), spec, true); err == nil {
		t.Fatal("oversized font accepted")
	}
}

func TestFullFrameMaskFollowsResolutionChanges(t *testing.T) {
	spec := config.Filter{ID: "privacy", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}}}
	for _, size := range []struct {
		value         string
		width, height int
	}{{"320x192", 320, 192}, {"640x360", 640, 360}} {
		t.Run(size.value, func(t *testing.T) {
			input := sample(t, media.CodecH264, size.value, 4, 0, 10)
			output := applyFilter(t, spec, input)
			info, err := inspect(output[0], videoInfo{})
			if err != nil || info.width != size.width || info.height != size.height {
				t.Fatalf("filtered dimensions = %dx%d, err=%v", info.width, info.height, err)
			}
			pixels := decodePictures(t, output, size.width, size.height)
			luma := size.width * size.height
			for i, value := range pixels[:luma] {
				if value > 28 {
					t.Fatalf("source escaped full-frame mask at pixel %d: luma=%d", i, value)
				}
			}
		})
	}
}

func TestDynamicChinese(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	font := "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"
	file, err := os.Open(font)
	if err != nil {
		t.Skip("install fonts-noto-cjk for dynamic Chinese text assertions")
	}
	defer file.Close()
	staged, err := os.Create(filepath.Join(dir, "cjk.ttc"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(staged, file)
	if staged.Close() != nil || err != nil {
		t.Fatal("copying font failed")
	}
	spec := config.Filter{ID: "text", Layers: []config.FilterLayer{
		{Type: "mask", Width: chartW, Height: chartH},
		{Type: "text", File: "event.txt", Font: "cjk.ttc", Size: 40, Anchor: "center", XPercent: new(50.0), YPercent: new(50.0)},
		{Type: "clock", Font: "cjk.ttc", Size: 12},
	}}
	units := sample(t, media.CodecH264, "192x128", 45, 0, 30)
	if err := Check(spec); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in, out := media.NewFanout(64), media.NewFanout(64)
	viewer, _ := out.SubscribeUnits(ctx)
	defer viewer.Stop()
	done := make(chan struct{})
	go func() { defer close(done); Run(ctx, spec, in, out) }()
	waitActive(t, in, true)
	for i, unit := range units {
		if i == 0 || i == 10 {
			value := "一一"
			if i > 0 {
				value = "画面"
			}
			if err := os.WriteFile(filepath.Join(dir, "event.txt"), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		in.PublishUnit(unit)
		time.Sleep(time.Second / 30)
	}
	var frames []media.AccessUnit
	for len(viewer.C) > 0 {
		u := nextUnit(t, viewer)
		if len(frames) != 0 && (u.Random || u.Discontinuity || u.PTS90k != frames[len(frames)-1].PTS90k+3000) {
			t.Fatal("text update interrupted stream")
		}
		frames = append(frames, u)
	}
	cancel()
	<-done
	if len(frames) < 40 {
		t.Fatalf("only received %d pictures", len(frames))
	}
	pixels := decodePictures(t, frames, chartW, chartH)
	ink := func(frame int) int {
		count := 0
		for y := 32; y < 96; y++ {
			for x := 44; x < 148; x++ {
				if pixels[frame*chartW*chartH*3/2+y*chartW+x] > 128 {
					count++
				}
			}
		}
		return count
	}
	before, after := ink(0), ink(len(frames)-1)
	t.Logf("%d continuous pictures, Chinese glyph pixels %d -> %d", len(frames), before, after)
	if before < 100 || after < 2*before {
		t.Fatal("Chinese text missing, unchanged or drawn as fallback boxes")
	}
	// Compare binary glyphs on a solid background across a wall-clock
	// second. Small compression differences alone must not pass this test.
	const pictureBytes = chartW * chartH * 3 / 2
	last := pixels[(len(frames)-1)*pictureBytes:]
	changed := 0
	for i, y := range pixels[:chartW*20] {
		if (y > 128) != (last[i] > 128) {
			changed++
		}
	}
	if changed < 3 {
		t.Fatal("clock text did not advance")
	}
	for i := range frames {
		checkPixel(t, pixels[i*pictureBytes:], chartW, 160, 110, 16)
	}
}

func TestPrivacyRecovery(t *testing.T) {
	units := chart(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in, out := media.NewFanout(16), media.NewFanout(16)
	viewer, _ := out.SubscribeUnits(ctx)
	defer viewer.Stop()
	spec := config.Filter{ID: "privacy", Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48, XPercent: new(100.0), YPercent: new(100.0), Anchor: "bottom-right"}}}
	go Run(ctx, spec, in, out)
	waitActive(t, in, true)
	// An undersized stream cannot accommodate the declared privacy area.
	bad := sample(t, media.CodecH264, "32x32", 4, 0, 10)
	in.PublishUnit(bad[0])
	waitActive(t, in, false)
	if _, sent := out.LastPTS(); sent {
		t.Fatal("privacy failure exposed the input")
	}
	waitActive(t, in, true)
	in.PublishUnit(units[1])
	for _, u := range units {
		in.PublishUnit(u)
	}
	u := nextUnit(t, viewer)
	if !u.Random || !u.Discontinuity || u.PTS90k != units[0].PTS90k {
		t.Fatal("unsafe recovery boundary")
	}
	p := decodePictures(t, []media.AccessUnit{u}, chartW, chartH)
	checkPixel(t, p, chartW, 164, 110, 16)
	checkPixel(t, p, chartW, 132, 110, 208)
}

func TestVAAPIVisuals(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_VAAPI") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_VAAPI=1 for a local VAAPI encode")
	}
	units := chart(t)
	spec := config.Filter{ID: "va", Encoder: "h264_vaapi", VAAPIQP: 23, Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48, XPercent: new(100.0), YPercent: new(100.0), Anchor: "bottom-right"}}}
	if err := Check(spec); err != nil {
		t.Fatal(err)
	}
	out := applyFilter(t, spec, units)
	if len(out) != len(units) || !out[0].Random {
		t.Fatalf("VAAPI produced %d pictures", len(out))
	}
	p := decodePictures(t, out, chartW, chartH)
	for i, u := range out {
		if u.PTS90k != units[i].PTS90k || u.DTS90k != u.PTS90k {
			t.Fatalf("VAAPI frame %d timing changed", i)
		}
		checkPixel(t, p, chartW, 164, 110, 16)
		checkPixel(t, p, chartW, 132, 110, 208)
		p = p[chartW*chartH*3/2:]
	}
	t.Run("HEVC", func(t *testing.T) {
		in := sample(t, media.CodecH265, "384x256", 24, 2, 20)
		spec.Width, spec.Height, spec.FPS, spec.GOP = chartW, chartH, 10, 5
		out := applyFilter(t, spec, in)
		if len(out) != 12 {
			t.Fatalf("VAAPI encoded %d/12 pictures", len(out))
		}
		pixels := decodePictures(t, out, chartW, chartH)
		var previous []byte
		for i, u := range out {
			if u.PTS90k != int64(i)*9000 || u.PTS90k != u.DTS90k || u.Random != (i%5 == 0) {
				t.Fatalf("VAAPI output %d PTS=%d DTS=%d IDR=%v", i, u.PTS90k, u.DTS90k, u.Random)
			}
			frame := pixels[:chartW*chartH*3/2]
			if bytes.Equal(previous, frame) {
				t.Fatalf("VAAPI picture %d frozen", i)
			}
			checkPixel(t, frame, chartW, 180, 116, 16)
			previous, pixels = frame, pixels[len(frame):]
		}
	})
}

func TestResizeBounds(t *testing.T) {
	info := videoInfo{width: 1920, height: 1080, fps: 25}
	for _, layer := range []config.FilterLayer{
		{Type: "mask", X: 640, Width: 32, Height: 32},
		{Type: "resize", Width: 1280, Height: 720},
	} {
		spec := config.Filter{ID: "bounds", Layers: []config.FilterLayer{{Type: "resize", Width: 640, Height: 360}, layer}}
		if err := config.ValidateFilter(spec); err != nil {
			t.Fatal(err)
		}
		if _, err := graph(spec, info, ""); err == nil {
			t.Fatal("accepted layer beyond reduced frame")
		}
	}
}
