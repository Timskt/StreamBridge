package config

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// A Filter describes one shared H.264 rendition of a source. Layers run in
// order, using pixels in the current image. Final scaling runs after them.
type Filter struct {
	ID                 string        `yaml:"id" json:"id"`
	Encoder            string        `yaml:"encoder,omitempty" json:"encoder"`
	Width              int           `yaml:"width,omitempty" json:"width"`
	Height             int           `yaml:"height,omitempty" json:"height"`
	FPS                int           `yaml:"fps,omitempty" json:"fps"`
	BitrateKbps        int           `yaml:"bitrate_kbps,omitempty" json:"bitrate_kbps"`
	GOP                int           `yaml:"gop,omitempty" json:"gop"`
	Mute               bool          `yaml:"mute,omitempty" json:"mute"`
	PlaceholderSeconds int           `yaml:"placeholder_seconds,omitempty" json:"placeholder_seconds"`
	Layers             []FilterLayer `yaml:"layers,omitempty" json:"layers"`
}

type FilterLayer struct {
	Type       string  `yaml:"type" json:"type"`
	Disabled   bool    `yaml:"disabled,omitempty" json:"disabled"`
	X          int     `yaml:"x,omitempty" json:"x"`
	Y          int     `yaml:"y,omitempty" json:"y"`
	Width      int     `yaml:"width,omitempty" json:"width"`
	Height     int     `yaml:"height,omitempty" json:"height"`
	Text       string  `yaml:"text,omitempty" json:"text"`
	File       string  `yaml:"file,omitempty" json:"file"`
	Color      string  `yaml:"color,omitempty" json:"color"`
	Size       int     `yaml:"size,omitempty" json:"size"`
	Angle      int     `yaml:"angle,omitempty" json:"angle"`
	Brightness float64 `yaml:"brightness,omitempty" json:"brightness"`
	Contrast   float64 `yaml:"contrast,omitempty" json:"contrast"`
	Saturation float64 `yaml:"saturation,omitempty" json:"saturation"`
}

func ValidateFilter(f Filter) error {
	if !safeSIPToken.MatchString(f.ID) {
		return errors.New("filter requires an id with letters, digits, dots, underscores or hyphens")
	}
	if f.Encoder != "" && f.Encoder != "libx264" && f.Encoder != "h264_nvenc" {
		return errors.New("filter encoder must be libx264 or h264_nvenc")
	}
	for _, dimension := range []int{f.Width, f.Height} {
		if dimension != 0 && (dimension < 16 || dimension > 8192 || dimension%2 != 0) {
			return errors.New("filter width and height must be even, 16-8192 or 0 for automatic sizing")
		}
	}
	if f.FPS < 0 || f.FPS > 120 || f.GOP < 0 || f.GOP > 1200 {
		return errors.New("filter fps must be 0-120 and gop 0-1200")
	}
	if f.PlaceholderSeconds < 0 || f.PlaceholderSeconds > 3600 {
		return errors.New("filter placeholder_seconds must be 0-3600")
	}
	if f.BitrateKbps != 0 && (f.BitrateKbps < 32 || f.BitrateKbps > 200000) {
		return errors.New("filter bitrate_kbps must be 32-200000 or 0 for the default")
	}
	if len(f.Layers) > 32 {
		return errors.New("filter supports up to 32 layers")
	}
	for i, layer := range f.Layers {
		if err := validateLayer(layer); err != nil {
			return fmt.Errorf("filter %q layer %d: %w", f.ID, i+1, err)
		}
	}
	return nil
}

func validateLayer(l FilterLayer) error {
	if l.X < 0 || l.X > 8192 || l.Y < 0 || l.Y > 8192 || l.Width < 0 || l.Width > 8192 || l.Height < 0 || l.Height > 8192 {
		return errors.New("coordinates and dimensions must be 0-8192")
	}
	if l.Color != "" && (len(l.Color) != 7 || l.Color[0] != '#' || strings.Trim(l.Color[1:], "0123456789abcdefABCDEF") != "") {
		return errors.New("color must be #RRGGBB")
	}
	if len(l.Text) > 1024 || !utf8.ValidString(l.Text) || strings.IndexByte(l.Text, 0) >= 0 {
		return errors.New("text must be up to 1024 bytes of UTF-8 without NUL")
	}
	if l.File != "" && (!safeSIPToken.MatchString(l.File) || len(l.File) > 128 || !filepath.IsLocal(l.File) || strings.HasPrefix(l.File, ".")) {
		return errors.New("file must be a plain asset filename")
	}
	for _, v := range []float64{l.Brightness, l.Contrast, l.Saturation} {
		if math.IsNaN(v) || v < -1 || v > 1 {
			return errors.New("brightness, contrast and saturation must be between -1 and 1")
		}
	}
	switch l.Type {
	case "text", "clock":
		if l.Size != 0 && (l.Size < 8 || l.Size > 256) {
			return errors.New("font size must be 8-256 or 0 for the default")
		}
		if l.Type == "text" && ((l.File == "") == (l.Text == "") || l.File != "" && !strings.EqualFold(filepath.Ext(l.File), ".txt")) {
			return errors.New("text requires either literal text or a .txt asset")
		}
	case "image":
		switch strings.ToLower(filepath.Ext(l.File)) {
		case ".png", ".jpg", ".jpeg":
		default:
			return errors.New("image requires a PNG or JPEG asset")
		}
	case "mask", "box", "crop", "mosaic", "blur":
		if l.Width < 2 || l.Height < 2 {
			return errors.New("region requires width and height of at least 2 pixels")
		}
		if l.Type != "mask" && l.Type != "box" && (l.X|l.Y|l.Width|l.Height)&1 != 0 {
			return errors.New("crop, mosaic and blur require even pixel coordinates and dimensions")
		}
		if l.Type == "mosaic" && (l.Size < 0 || l.Size == 1 || l.Size > 128) {
			return errors.New("mosaic size must be 2-128 or 0 for the default")
		}
		if (l.Type == "box" || l.Type == "blur") && (l.Size < 0 || l.Size > 64) {
			return errors.New("box or blur size must be 0-64")
		}
	case "rotate":
		if l.Angle != 90 && l.Angle != 180 && l.Angle != 270 {
			return errors.New("rotation must be 90, 180 or 270 degrees clockwise")
		}
	case "hflip", "vflip", "eq", "sharpen", "denoise", "dehaze":
	default:
		return errors.New("unsupported filter layer type")
	}
	return nil
}
