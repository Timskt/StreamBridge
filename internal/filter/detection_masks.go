//go:build !lite && !liteweb

package filter

import (
	"image"
	"math"

	"streambridge/internal/config"
)

// Resolve the same origin, anchor and chroma alignment in the encoder graph
// and in privacy checks for metadata in final-output pixel coordinates.
func positionLayer(l config.FilterLayer, width, height int) (config.FilterLayer, bool) {
	if l.XPercent != nil {
		l.X = int(math.Round(*l.XPercent * float64(width) / 100))
	}
	if l.YPercent != nil {
		l.Y = int(math.Round(*l.YPercent * float64(height) / 100))
	}
	switch l.Type {
	case "mask", "box", "mosaic", "blur", "crop":
		if l.FullFrame {
			l.X, l.Y, l.Width, l.Height = 0, 0, width, height
		} else {
			ax, ay := anchorWeights(l.Anchor)
			l.X -= l.Width * ax / 2
			l.Y -= l.Height * ay / 2
		}
		if l.X < 0 || l.Y < 0 || l.X+l.Width > width || l.Y+l.Height > height {
			return l, false
		}
		if l.Type != "mask" && l.Type != "box" {
			l.X &^= 1
			l.Y &^= 1
		}
	}
	return l, true
}

// DetectionMasks maps protected regions to the image given to the model.
// Round outward so that a fraction of a masked pixel stays protected.
// Callers must reject metadata when output geometry cannot be proven.
func DetectionMasks(masks []image.Rectangle, spec config.Filter, width, height, jpegWidth, jpegHeight int) ([]image.Rectangle, bool) {
	if width < 1 || height < 1 || width > 8192 || height > 8192 {
		return nil, false
	}
	resize := func(w, h int) {
		for i, rect := range masks {
			if !rect.Empty() {
				masks[i] = image.Rect(rect.Min.X*w/width, rect.Min.Y*h/height,
					(rect.Max.X*w+width-1)/width, (rect.Max.Y*h+height-1)/height)
			}
		}
		width, height = w, h
	}
	for _, layer := range spec.Layers {
		if layer.Disabled {
			continue
		}
		layer, ok := positionLayer(layer, width, height)
		if !ok {
			return nil, false
		}
		switch layer.Type {
		case "video":
			return nil, false
		case "image":
			if layer.FullFrame {
				return nil, false
			}
		case "mask", "mosaic", "blur":
			masks = append(masks, image.Rect(layer.X, layer.Y, layer.X+layer.Width, layer.Y+layer.Height))
		case "crop":
			if layer.Keyframes != nil {
				return nil, false
			}
			crop := image.Rect(layer.X, layer.Y, layer.X+layer.Width, layer.Y+layer.Height)
			for i, rect := range masks {
				masks[i] = rect.Intersect(crop).Sub(crop.Min)
			}
			width, height = layer.Width, layer.Height
		case "resize":
			resize(layer.Width, layer.Height)
		case "rotate", "hflip", "vflip":
			for i, rect := range masks {
				x1, y1, x2, y2 := rect.Min.X, rect.Min.Y, rect.Max.X, rect.Max.Y
				switch {
				case layer.Type == "hflip":
					masks[i] = image.Rect(width-x2, y1, width-x1, y2)
				case layer.Type == "vflip":
					masks[i] = image.Rect(x1, height-y2, x2, height-y1)
				case layer.Angle == 90:
					masks[i] = image.Rect(height-y2, x1, height-y1, x2)
				case layer.Angle == 180:
					masks[i] = image.Rect(width-x2, height-y2, width-x1, height-y1)
				case layer.Angle == 270:
					masks[i] = image.Rect(y1, width-x2, y2, width-x1)
				}
			}
			if layer.Type == "rotate" && layer.Angle != 180 {
				width, height = height, width
			}
		}
	}
	w, h, err := dimensions(width, height, spec.Width, spec.Height)
	if err != nil || (jpegWidth != 0 || jpegHeight != 0) && (jpegWidth != w || jpegHeight != h) {
		return nil, false
	}
	resize(w, h)
	return masks, true
}
