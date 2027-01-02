//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"errors"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/gofont/goregular"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestCanvasWidgetSystemFontLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.ttf")
	if err := os.WriteFile(path, goregular.TTF, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 33<<20); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FONT", path)
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	spec := config.Filter{Layers: []config.FilterLayer{{Type: "widget", Width: 240, Height: 96,
		Widget: &config.CanvasWidget{Kind: "progress", Variable: "business:load"}}}}
	a, err := prepareAssets(t.Context(), spec, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.widgetFonts) != 1 {
		a.close()
		t.Fatal("large system font was not loaded")
	}
	a.close()
	spec.Layers[0].Font = "panel.ttf"
	if a, err := prepareAssets(t.Context(), spec, false); err == nil {
		a.close()
		t.Fatal("system font allowance leaked to explicit assets")
	}
}

func widgetPictureInput(t *testing.T, width, height, count int) []media.AccessUnit {
	t.Helper()
	var raw bytes.Buffer
	frame := bytes.Repeat([]byte{128}, width*height*3/2)
	for i := range count {
		for y := 8; y < 24; y++ {
			for x := range width {
				value := byte(128)
				if x >= 12*(i%20) && x < 12*(i%20)+12 {
					value = 219
				}
				frame[y*width+x] = value
			}
		}
		raw.Write(frame)
	}
	cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", "384x256", "-r", "10", "-i", "pipe:0",
		"-an", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-qp", "1", "-bf", "0", "-g", "10",
		"-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1")
	cmd.Stdin = &raw
	var units []media.AccessUnit
	err := readVideo(bytes.NewReader(runCommand(t, cmd)), func(u media.AccessUnit) error {
		units = append(units, u)
		return nil
	})
	if !errors.Is(err, io.EOF) || len(units) != count {
		t.Fatalf("widget picture input: %d frames, %v", len(units), err)
	}
	return units
}

func TestCanvasWidgetsDynamicDecodedOutput(t *testing.T) {
	const width, height, count = 384, 256, 66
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
	type example struct {
		kind, title, first, second string
	}
	examples := []example{
		{"table", "实况", `{"温度":26,"风机":"关闭"}`, `{"温度":32,"风机":"运行"}`},
		{"line", "趋势", `[15,20,40,20,30]`, `[90,80,95,80,75]`},
		{"gauge", "水位", `15`, `90`},
		{"progress", "进度", `20`, `85`},
		{"alerts", "告警", `["LOW"]`, `["FILTER ERROR","HIGH","OFFLINE"]`},
	}
	spec := config.Filter{ID: "widgets", BitrateKbps: 1500}
	for i, example := range examples {
		spec.Layers = append(spec.Layers, config.FilterLayer{Type: "widget", X: i % 3 * 128, Y: 42 + i/3*92,
			Width: 128, Height: 80, Widget: &config.CanvasWidget{Kind: example.kind, Variable: "business:" + example.kind, Title: example.title, RefreshMS: 500}})
	}
	// A mask across one panel and source pixels must remain on every frame.
	spec.Layers = append(spec.Layers, config.FilterLayer{Type: "mask", X: 360, Y: 26, Width: 24, Height: 40})
	p.SetWidgetBindings(spec.WidgetVariableKeys())
	for _, example := range examples {
		p.SetWidgetVariable("business:"+example.kind, []byte(example.first), time.Now().Add(4*time.Second))
	}
	p.SetWidgetVariable("business:unknown", []byte(`"unbound"`), time.Now().Add(time.Minute))
	if len(p.widgetSnapshot("business:unknown", time.Now()).json) != 0 {
		t.Fatal("unbound value accepted")
	}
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
		if i == 21 {
			until := time.Now().Add(2250 * time.Millisecond)
			for _, example := range examples {
				p.SetWidgetVariable("business:"+example.kind, []byte(example.second), until)
			}
		}
		u.Received = time.Now()
		if err := source.PublishUnit(u); err != nil {
			t.Fatal(err)
		}
	}
	var units []media.AccessUnit
	for frame := range viewer.Frames(ctx) {
		units = append(units, *frame.Unit)
		if len(units) >= count-2 {
			break
		}
	}
	if s := p.Snapshot(); len(units) < count-2 || s.Starts != 1 || s.PID == 0 {
		t.Fatalf("unexpected live output: frames=%d encoder=%+v", len(units), s)
	}
	const size = width * height * 3 / 2
	pixels := decodePictures(t, units, width, height)
	for i, u := range units {
		if u.PTS90k != int64(i)*9000 || u.DTS90k != u.PTS90k {
			t.Fatalf("frame %d PTS %d DTS %d", i, u.PTS90k, u.DTS90k)
		}
		checkPixel(t, pixels[i*size:], width, 364, 35, 16)
		checkPixel(t, pixels[i*size:], width, 364, 57, 16)
		if i > 0 && bytes.Equal(pixels[(i-1)*size+8*width:(i-1)*size+24*width], pixels[i*size+8*width:i*size+24*width]) {
			t.Fatalf("frozen input pictures at %d", i)
		}
	}
	for i, example := range examples {
		l := spec.Layers[i]
		diff := func(a, b int) int {
			var changed int
			for y := l.Y + 24; y < l.Y+l.Height; y++ {
				for x := l.X; x < l.X+l.Width; x++ {
					index := y*width + x
					if d := int(pixels[a*size+index]) - int(pixels[b*size+index]); d > 20 || d < -20 {
						changed++
					}
				}
			}
			return changed
		}
		t.Logf("%s pixels changed on update / expiry: %d / %d", example.kind, diff(16, 37), diff(37, 59))
		if diff(16, 37) < 20 || diff(37, 59) < 25 || diff(57, 59) > 4 {
			t.Errorf("%s data did not update and expire in the decoded output", example.kind)
		}
	}
	viewer.Stop()
	for source.Active() || p.Snapshot().PID != 0 {
		if ctx.Err() != nil {
			t.Fatalf("widget encoder or input subscription remained active: %+v", p.Snapshot())
		}
		time.Sleep(time.Millisecond)
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatalf("private widget renders were not released: %d entries, %v", len(entries), err)
	}
}

func BenchmarkCanvasWidgetRefresh(b *testing.B) {
	layer := config.FilterLayer{Type: "widget", Width: 240, Height: 120,
		Widget: &config.CanvasWidget{Kind: "line", Variable: "business:trend", Title: "Trend"}}
	raw := []byte(`[12,11,12,13,9,10,11,10,9,10,11,8,8,9,12,13,18,14,13,12]`)
	painter := newWidgetPainter(image.NewRGBA(image.Rect(0, 0, layer.Width, layer.Height)), basicfont.Face7x13)
	b.Run("paint changed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			painter.paint(layer, raw)
		}
	})
	b.Run("unchanged source frame", func(b *testing.B) {
		var p Processing
		p.SetWidgetBindings([]string{layer.Widget.Variable})
		now := time.Now()
		p.SetWidgetVariable(layer.Widget.Variable, raw, now.Add(time.Hour))
		a := &assets{dir: b.TempDir()}
		if err := a.prepareWidget([]config.FilterLayer{layer}, 0, filepath.Join(a.dir, "layer0.pam"), false); err != nil {
			b.Fatal(err)
		}
		defer a.close()
		if err := a.refreshWidgets(&p, now); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			if err := a.refreshWidgets(&p, now.Add(100*time.Millisecond)); err != nil {
				b.Fatal(err)
			}
		}
	})
}
