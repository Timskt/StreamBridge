//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"encoding/json"
	"image"
	"unicode/utf8"

	"github.com/skip2/go-qrcode"

	"streambridge/internal/config"
)

func widgetQRValue(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	// An escaped ASCII byte takes at most six JSON bytes. Bound the
	// decoder separately from the generic widget snapshot budget.
	if len(raw) < 2 || len(raw) > 2+6*config.MaxWidgetQRTextBytes || raw[0] != '"' || !utf8.Valid(raw) {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) != nil || !config.ValidWidgetQRText(text) {
		return ""
	}
	return text
}

func (p *widgetPainter) paintQR(text string) {
	if text != "" {
		if code, err := qrcode.New(text, qrcode.Medium); err == nil {
			// Bitmap includes the ISO quiet zone. Draw it as integer-sized
			// black and white squares, centered in the rectangular layer.
			bitmap := code.Bitmap()
			width, height := p.Bounds().Dx(), p.Bounds().Dy()
			module := min(width, height) / len(bitmap)
			if module >= 3 {
				p.box(p.Bounds(), image.White)
				side := len(bitmap) * module
				x, y := (width-side)/2, (height-side)/2
				for row, cells := range bitmap {
					for col, black := range cells {
						if black {
							left, top := x+col*module, y+row*module
							p.box(image.Rect(left, top, left+module, top+module), image.Black)
						}
					}
				}
				return
			}
		}
	}
	p.box(p.Bounds(), widgetBg)
	p.label("--", p.Bounds().Dx()/2-7, p.Bounds().Dy()/2+4, 14, widgetMuted)
}
