//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
	"golang.org/x/image/font/basicfont"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestCanvasWidgetQRValue(t *testing.T) {
	for _, value := range []string{"北门值守", strings.Repeat("码", 32), strings.Repeat("a", 96)} {
		raw, err := json.Marshal(value)
		if err != nil || widgetQRValue(raw) != value {
			t.Fatal("valid QR content rejected", err)
		}
		raster := image.NewRGBA(image.Rect(0, 0, 160, 160))
		newWidgetPainter(raster, basicfont.Face7x13).paintQR(value)
		if decoded := scanCanvasQR(raster); decoded != value {
			t.Fatal("minimum-size symbol did not scan")
		}
	}
	if got := widgetQRValue([]byte(`"` + strings.Repeat(`a`, 96) + `"`)); got != strings.Repeat("a", 96) {
		t.Fatal("valid maximally escaped JSON did not decode")
	}
	for _, raw := range []string{`null`, `12`, `true`, `["value"]`, `{"value":"ok"}`, `""`, `" "`, `"abc‮def"`, `"bad
line"`, `"` + strings.Repeat("a", 97) + `"`} {
		if widgetQRValue([]byte(raw)) != "" {
			t.Fatal("invalid QR content accepted")
		}
	}
}

func scanCanvasQR(raster image.Image) string {
	bitmap, err := gozxing.NewBinaryBitmapFromImage(raster)
	if err != nil {
		return ""
	}
	result, err := qrcode.NewQRCodeReader().DecodeWithoutHints(bitmap)
	if err != nil {
		return ""
	}
	return result.GetText()
}

func TestCanvasWidgetQRFixedAssetHasNoRefreshWork(t *testing.T) {
	const contents = "北门值守"
	spec := config.Filter{Layers: []config.FilterLayer{{Type: "widget", Width: 160, Height: 160,
		Widget: &config.CanvasWidget{Kind: "qr", Text: contents}}}}
	a, err := prepareAssets(t.Context(), spec, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if len(a.widgets) != 0 || len(a.widgetFonts) != 0 {
		t.Fatal("fixed QR retained a dynamic raster or opened a font")
	}
	path := filepath.Join(a.dir, assetName(0, spec.Layers[0]))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, pixels, found := bytes.Cut(data, []byte("ENDHDR\n"))
	if !found || len(pixels) != 160*160*4 {
		t.Fatal("unexpected fixed QR raster")
	}
	raster := &image.RGBA{Pix: pixels, Stride: 160 * 4, Rect: image.Rect(0, 0, 160, 160)}
	if scanCanvasQR(raster) != contents {
		t.Fatal("fixed private raster did not scan")
	}
}

func TestCanvasWidgetQRDecodedOutput(t *testing.T) {
	const width, height, count = 384, 256, 63
	const fixed, first, second = "北门值守", "https://example.invalid/a", "第二条公开消息"
	const key = "business:public_code"
	input := widgetPictureInput(t, width, height, count)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	t.Setenv("TMP", scratch)
	t.Setenv("TEMP", scratch)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	source, target := media.NewFanout(16), media.NewFanout(96)
	viewer, _ := target.SubscribeUnits(ctx)
	defer viewer.Stop()
	var p Processing
	spec := config.Filter{ID: "qr", BitrateKbps: 1800, Layers: []config.FilterLayer{
		{Type: "widget", X: 0, Y: 38, Width: 168, Height: 180, Widget: &config.CanvasWidget{Kind: "qr", Text: fixed}},
		{Type: "widget", X: 176, Y: 38, Width: 160, Height: 160, Widget: &config.CanvasWidget{Kind: "qr", Variable: key, RefreshMS: 500}},
		{Type: "mask", X: 350, Y: 10, Width: 34, Height: 212},
	}}
	if err := config.ValidateFilter(spec); err != nil {
		t.Fatal(err)
	}
	p.SetWidgetBindings(spec.WidgetVariableKeys())
	done := make(chan struct{})
	go func() { defer close(done); p.RunLimitedWithClock(ctx, spec, source, target, nil, nil) }()
	defer func() { cancel(); <-done }()
	for !source.Active() {
		if ctx.Err() != nil {
			t.Fatalf("missing source subscription: %+v", p.Snapshot())
		}
		time.Sleep(time.Millisecond)
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for i, u := range input {
		select {
		case <-ctx.Done():
			t.Fatalf("publish frame %d: %+v", i, p.Snapshot())
		case <-tick.C:
		}
		switch i {
		case 10:
			p.SetWidgetVariable(key, []byte(`"`+first+`"`), time.Now().Add(5*time.Second))
		case 24:
			p.SetWidgetVariable(key, []byte(`42`), time.Now().Add(5*time.Second))
		case 38:
			p.SetWidgetVariable(key, []byte(`"`+second+`"`), time.Now().Add(1300*time.Millisecond))
		}
		u.Received = time.Now()
		if err := source.PublishUnit(u); err != nil {
			t.Fatal(err)
		}
	}
	var units []media.AccessUnit
	for frame := range viewer.Frames(ctx) {
		units = append(units, *frame.Unit)
		if len(units) == count-2 {
			break
		}
	}
	if s := p.Snapshot(); len(units) != count-2 || s.Starts != 1 || s.PID == 0 {
		t.Fatalf("unexpected live output: frames=%d encoder=%+v", len(units), s)
	}
	const size = width * height * 3 / 2
	pixels := decodePictures(t, units, width, height)
	for i, u := range units {
		if u.PTS90k != int64(i)*9000 || u.DTS90k != u.PTS90k {
			t.Fatalf("frame %d PTS %d DTS %d", i, u.PTS90k, u.DTS90k)
		}
		checkPixel(t, pixels[i*size:], width, 362, 66, 16)
		if i > 0 && bytes.Equal(pixels[(i-1)*size+8*width:(i-1)*size+24*width], pixels[i*size+8*width:i*size+24*width]) {
			t.Fatalf("frozen input pictures at %d", i)
		}
	}
	for _, check := range []struct {
		name       string
		start, end int
		want       string
	}{
		{"initial placeholder", 4, 10, ""},
		{"first code", 15, 26, first},
		{"bad value placeholder", 29, 40, ""},
		{"second code", 43, 54, second},
		{"expired placeholder", 55, 61, ""},
	} {
		var consecutive, longest int
		var states strings.Builder
		for frame := check.start; frame < check.end; frame++ {
			y := &image.Gray{Pix: pixels[frame*size:][:width*height], Stride: width, Rect: image.Rect(0, 0, width, height)}
			if got := scanCanvasQR(y.SubImage(image.Rect(0, 38, 168, 218))); got != fixed {
				t.Fatalf("fixed code did not scan on frame %d", frame)
			}
			// A scanner miss alone cannot establish that the placeholder replaced the code.
			got := scanCanvasQR(y.SubImage(image.Rect(176, 38, 336, 198)))
			placeholder := got == "" && y.GrayAt(184, 46).Y < 48
			switch {
			case placeholder:
				states.WriteByte('-')
			case got == first:
				states.WriteByte('1')
			case got == second:
				states.WriteByte('2')
			default:
				states.WriteByte('?')
			}
			if got == check.want && (got != "" || placeholder) {
				consecutive++
				longest = max(longest, consecutive)
			} else {
				consecutive = 0
			}
		}
		if longest < 3 {
			t.Fatalf("%s ran for %d consecutive frames in [%d,%d), want at least 3; decoded states %s (- placeholder, 1 first, 2 second, ? unreadable)",
				check.name, longest, check.start, check.end, &states)
		}
	}
	viewer.Stop()
	for source.Active() || p.Snapshot().PID != 0 {
		if ctx.Err() != nil {
			t.Fatalf("QR encoder or input subscription remained active: %+v", p.Snapshot())
		}
		time.Sleep(time.Millisecond)
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatalf("private QR rasters were not released: %d entries, %v", len(entries), err)
	}
	t.Logf("%d decoded moving frames at 10 fps, fixed QR scanned over all phases, dynamic QR appeared twice and cleared after invalid input and TTL", len(units))
}

func BenchmarkCanvasWidgetQRPaint(b *testing.B) {
	value := strings.Repeat("码", 32)
	raster := image.NewRGBA(image.Rect(0, 0, 160, 160))
	painter := newWidgetPainter(raster, basicfont.Face7x13)
	b.ReportAllocs()
	for b.Loop() {
		painter.paintQR(value)
	}
}
