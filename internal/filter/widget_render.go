//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"

	"streambridge/internal/config"
)

type widgetPainter struct {
	*image.RGBA
	text font.Drawer
}

var (
	widgetBg    = image.NewUniform(color.RGBA{R: 13, G: 25, B: 38, A: 255})
	widgetTrack = image.NewUniform(color.RGBA{R: 37, G: 56, B: 72, A: 255})
	widgetInk   = image.NewUniform(color.RGBA{R: 238, G: 246, B: 251, A: 255})
	widgetMuted = image.NewUniform(color.RGBA{R: 167, G: 187, B: 202, A: 255})
)

func newWidgetPainter(raster *image.RGBA, face font.Face) *widgetPainter {
	return &widgetPainter{RGBA: raster, text: font.Drawer{Face: face, Dst: raster}}
}

// One complete opaque raster keeps labels, exact values and graphics on the
// same frame. No variable data enters the FFmpeg graph or the child arguments.
func (p *widgetPainter) paint(layer config.FilterLayer, raw []byte) {
	p.box(p.Bounds(), widgetBg)
	w := layer.Widget
	accent := image.NewUniform(color.RGBA{R: 82, G: 221, B: 181, A: 255})
	if rgb, err := strconv.ParseUint(strings.TrimPrefix(layer.Color, "#"), 16, 24); err == nil {
		accent.C = color.RGBA{R: uint8(rgb >> 16), G: uint8(rgb >> 8), B: uint8(rgb), A: 255}
	}
	width, height := p.Bounds().Dx(), p.Bounds().Dy()
	metrics := p.text.Face.Metrics()
	rowHeight := max(13, metrics.Height.Ceil()+3)
	header := 8 + metrics.Ascent.Ceil()
	if title := w.Title; title != "" {
		p.label(title, 8, header, width-16, widgetInk)
	}
	content := header + 7
	if w.Title == "" {
		content = 8
	}
	p.box(image.Rect(8, content-2, width-8, content-1), widgetTrack)

	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if !json.Valid(raw) || decoder.Decode(&value) != nil {
		value = nil
	}
	var rendered bool
	switch w.Kind {
	case "table", "alerts":
		rendered = p.rows(w.Kind, value, content, rowHeight, accent)
	case "line":
		rendered = p.series(w, value, content, accent)
	case "progress", "gauge":
		if number, ok := widgetNumber(value); ok {
			minimum, maximum := w.Range()
			fraction := clampedWidgetValue(number, minimum, maximum)
			reading := widgetReading(value, w.Unit)
			if w.Kind == "progress" {
				y := (content + height) / 2
				p.label(reading, 8, y, width-16, widgetInk)
				p.box(image.Rect(8, y+6, width-8, y+12), widgetTrack)
				p.box(image.Rect(8, y+6, 8+int(fraction*float64(width-16)), y+12), accent)
			} else {
				p.gauge(content, fraction, reading, accent)
			}
			rendered = true
		}
	}
	if !rendered {
		p.label("--", 8, (content+height)/2+4, width-16, widgetMuted)
	}
}

func (p *widgetPainter) rows(kind string, value any, top, height int, accent *image.Uniform) bool {
	width := p.Bounds().Dx()
	capacity := max(0, min(12, (p.Bounds().Dy()-top-3)/height))
	y := top
	baseline := p.text.Face.Metrics().Ascent.Ceil()
	if data, ok := value.(map[string]any); ok && kind == "table" {
		keys := make([]string, 0, len(data))
		for key := range data {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys[:min(capacity, len(keys))] {
			p.label(widgetString(key), 8, y+baseline, width/2-12, accent)
			p.label(widgetCell(data[key]), width/2+5, y+baseline, width/2-13, widgetInk)
			p.box(image.Rect(8, y+height-2, width-8, y+height-1), widgetTrack)
			y += height
		}
	} else if data, ok := value.([]any); ok && kind == "alerts" {
		for _, item := range data[:min(capacity, len(data))] {
			label, ok := item.(string)
			if !ok {
				continue
			}
			p.box(image.Rect(9, y+3, 14, y+8), accent)
			p.label(widgetString(label), 19, y+baseline, width-27, widgetInk)
			p.box(image.Rect(8, y+height-2, width-8, y+height-1), widgetTrack)
			y += height
		}
	}
	return y > top
}

func (p *widgetPainter) series(w *config.CanvasWidget, value any, top int, accent *image.Uniform) bool {
	values, ok := value.([]any)
	if !ok || len(values) < 2 {
		return false
	}
	values = values[max(0, len(values)-64):]
	var points [64]float64
	for i, value := range values {
		number, ok := widgetNumber(value)
		if !ok {
			return false
		}
		points[i] = number
	}
	width, height := p.Bounds().Dx(), p.Bounds().Dy()
	baseline := top + p.text.Face.Metrics().Ascent.Ceil()
	p.label(widgetReading(values[len(values)-1], w.Unit), 8, baseline, width-16, widgetInk)
	begin, end := baseline+6, height-7
	for i := range 3 {
		y := begin + (end-begin)*i/2
		p.box(image.Rect(8, y, width-8, y+1), widgetTrack)
	}
	minimum, maximum := w.Range()
	var x, y int
	for i, number := range points[:len(values)] {
		nextX := 8 + (width-17)*i/(len(values)-1)
		nextY := end - int(clampedWidgetValue(number, minimum, maximum)*float64(end-begin))
		if i != 0 {
			p.segment(x, y, nextX, nextY, accent)
		}
		x, y = nextX, nextY
	}
	return true
}

func (p *widgetPainter) gauge(top int, fraction float64, reading string, accent *image.Uniform) {
	width, height := p.Bounds().Dx(), p.Bounds().Dy()
	x, y := width/2, height-10
	radius := min(width/2-12, y-top-3)
	steps := 32
	previousX, previousY := x-radius, y
	limit := int(math.Round(fraction * float64(steps)))
	for i := 1; i <= steps; i++ {
		angle := math.Pi * float64(steps-i) / float64(steps)
		nextX := x + int(math.Round(float64(radius)*math.Cos(angle)))
		nextY := y - int(math.Round(float64(radius)*math.Sin(angle)))
		ink := widgetTrack
		if i <= limit {
			ink = accent
		}
		p.segment(previousX, previousY, nextX, nextY, ink)
		previousX, previousY = nextX, nextY
	}
	textWidth := min(radius*2-5, font.MeasureString(p.text.Face, reading).Ceil())
	p.label(reading, x-textWidth/2, y-2, textWidth, widgetInk)
}

func (p *widgetPainter) label(s string, x, y, width int, ink *image.Uniform) {
	if width < 1 || s == "" {
		return
	}
	if font.MeasureString(p.text.Face, s).Ceil() > width {
		ellipsis := "..."
		limit := width - font.MeasureString(p.text.Face, ellipsis).Ceil()
		var occupied fixed.Int26_6
		for i, glyph := range s {
			advance, _ := p.text.Face.GlyphAdvance(glyph)
			occupied += advance
			if occupied.Ceil() > limit {
				s = s[:i] + ellipsis
				break
			}
		}
	}
	p.text.Src = ink
	p.text.Dot = fixed.P(x, y)
	p.text.DrawString(s)
}

func (p *widgetPainter) box(rect image.Rectangle, ink *image.Uniform) {
	draw.Draw(p.RGBA, rect, ink, image.Point{}, draw.Src)
}

func (p *widgetPainter) segment(x, y, endX, endY int, ink *image.Uniform) {
	dx, dy := endX-x, endY-y
	steps := max(dx, -dx, dy, -dy, 1)
	for i := 0; i <= steps; i++ {
		px, py := x+i*dx/steps, y+i*dy/steps
		p.box(image.Rect(px, py, px+2, py+2), ink)
	}
}

func widgetNumber(value any) (float64, bool) {
	if n, ok := value.(json.Number); ok {
		result, err := n.Float64()
		return result, err == nil && !math.IsInf(result, 0) && !math.IsNaN(result)
	}
	return 0, false
}

func clampedWidgetValue(value, minimum, maximum float64) float64 {
	return (max(minimum, min(maximum, value)) - minimum) / (maximum - minimum)
}

func widgetReading(value any, unit string) string {
	return strings.TrimSpace(widgetCell(value) + " " + unit)
}

func widgetCell(value any) string {
	switch v := value.(type) {
	case string:
		return widgetString(v)
	case json.Number:
		return widgetString(v.String())
	case bool:
		return strconv.FormatBool(v)
	default:
		return "--"
	}
}

func widgetString(value string) string {
	var clean strings.Builder
	count := 0
	for _, r := range value {
		if count >= 64 {
			clean.WriteString("...")
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) {
			r = ' '
		}
		clean.WriteRune(r)
		count++
	}
	return clean.String()
}
