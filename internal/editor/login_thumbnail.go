//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"image"
	"image/png"

	"streambridge/internal/assets"
)

// Re-encode pixels so neither EXIF nor trailing data can leave the catalog.
// One thumbnail is cached per server. The source is limited to 1 MP.
func loginThumbnail(name string) []byte {
	catalog, err := assets.FromEnvironment()
	if err != nil {
		return nil
	}
	defer catalog.Close()
	raw, meta, err := catalog.ReadImage(context.Background(), name)
	if err != nil || meta.Width > 1024 || meta.Height > 1024 {
		return nil
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	edge := max(meta.Width, meta.Height, 160)
	width, height := max(1, meta.Width*160/edge), max(1, meta.Height*160/edge)
	small := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			small.Set(x, y, src.At((2*x+1)*meta.Width/(2*width), (2*y+1)*meta.Height/(2*height)))
		}
	}
	var out bytes.Buffer
	if png.Encode(&out, small) != nil {
		return nil
	}
	return out.Bytes()
}
