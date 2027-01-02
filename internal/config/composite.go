package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// Composite lays out direct camera inputs in a grid or as overlapping tiles.
// Width and Height describe the complete H.264 canvas.
type Composite struct {
	Sources []string `yaml:"sources" json:"sources"`
	// AudioSource selects one source in Sources for G.711 passthrough. Empty means mute.
	AudioSource    string          `yaml:"audio_source,omitempty" json:"audio_source,omitempty"`
	TileTransforms []CompositeTile `yaml:"tile_transforms,omitempty" json:"tile_transforms,omitempty"`
	Layout         string          `yaml:"layout,omitempty" json:"layout,omitempty"`
	Columns        int             `yaml:"columns,omitempty" json:"columns"`
	Width          int             `yaml:"width,omitempty" json:"width"`
	Height         int             `yaml:"height,omitempty" json:"height"`
	FPS            int             `yaml:"fps,omitempty" json:"fps"`
	BitrateKbps    int             `yaml:"bitrate_kbps,omitempty" json:"bitrate_kbps"`
}

// CompositeTile independently transforms one view before it is scaled into
// its layout cell. Crop and mask coordinates are percentages of the source.
type CompositeTile struct {
	CropXPercent      int     `yaml:"crop_x_percent,omitempty" json:"crop_x_percent,omitempty"`
	CropYPercent      int     `yaml:"crop_y_percent,omitempty" json:"crop_y_percent,omitempty"`
	CropWidthPercent  int     `yaml:"crop_width_percent,omitempty" json:"crop_width_percent,omitempty"`
	CropHeightPercent int     `yaml:"crop_height_percent,omitempty" json:"crop_height_percent,omitempty"`
	ScalePercent      int     `yaml:"scale_percent,omitempty" json:"scale_percent,omitempty"`
	Rotation          int     `yaml:"rotation,omitempty" json:"rotation,omitempty"`
	MirrorHorizontal  bool    `yaml:"mirror_horizontal,omitempty" json:"mirror_horizontal,omitempty"`
	MirrorVertical    bool    `yaml:"mirror_vertical,omitempty" json:"mirror_vertical,omitempty"`
	Brightness        float64 `yaml:"brightness,omitempty" json:"brightness,omitempty"`
	Contrast          float64 `yaml:"contrast,omitempty" json:"contrast,omitempty"`
	Saturation        float64 `yaml:"saturation,omitempty" json:"saturation,omitempty"`
	CompositeRect     `yaml:",inline"`
	DelaySeconds      int             `yaml:"delay_seconds,omitempty" json:"delay_seconds,omitempty"`
	PrivacyMasks      []CompositeRect `yaml:"privacy_masks,omitempty" json:"privacy_masks,omitempty"`
}

type CompositeRect struct {
	XPercent      int `yaml:"x_percent,omitempty" json:"x_percent,omitempty"`
	YPercent      int `yaml:"y_percent,omitempty" json:"y_percent,omitempty"`
	WidthPercent  int `yaml:"width_percent,omitempty" json:"width_percent,omitempty"`
	HeightPercent int `yaml:"height_percent,omitempty" json:"height_percent,omitempty"`
}

func (r CompositeRect) valid(minSize int) bool {
	return r.WidthPercent >= minSize && r.WidthPercent <= 100 && r.HeightPercent >= minSize && r.HeightPercent <= 100 &&
		r.XPercent >= 0 && r.XPercent <= 100-r.WidthPercent && r.YPercent >= 0 && r.YPercent <= 100-r.HeightPercent
}

func (t CompositeTile) WithDefaults() CompositeTile {
	if t.CropWidthPercent == 0 {
		t.CropWidthPercent = 100
	}
	if t.CropHeightPercent == 0 {
		t.CropHeightPercent = 100
	}
	if t.ScalePercent == 0 {
		t.ScalePercent = 100
	}
	if t.WidthPercent == 0 {
		t.WidthPercent = 100
	}
	if t.HeightPercent == 0 {
		t.HeightPercent = 100
	}
	return t
}

func (t CompositeTile) Validate() error {
	t = t.WithDefaults()
	if t.CropXPercent < 0 || t.CropYPercent < 0 || t.CropWidthPercent < 25 || t.CropWidthPercent > 100 || t.CropHeightPercent < 25 || t.CropHeightPercent > 100 || t.CropXPercent > 100-t.CropWidthPercent || t.CropYPercent > 100-t.CropHeightPercent {
		return errors.New("crop percentages must be 0-100 and leave a crop window of at least 25% per axis")
	}
	if t.ScalePercent < 25 || t.ScalePercent > 100 {
		return errors.New("scale_percent must be between 25 and 100")
	}
	if t.Rotation != 0 && t.Rotation != 90 && t.Rotation != 180 && t.Rotation != 270 {
		return errors.New("rotation must be 0, 90, 180 or 270 degrees clockwise")
	}
	for _, value := range []float64{t.Brightness, t.Contrast, t.Saturation} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < -1 || value > 1 {
			return errors.New("tile brightness, contrast and saturation must be between -1 and 1")
		}
	}
	if !t.CompositeRect.valid(5) {
		return errors.New("tile layout rectangle must fit the canvas and measure at least 5% on each axis")
	}
	if t.DelaySeconds < 0 || t.DelaySeconds > 60 {
		return errors.New("delay_seconds must be between 0 and 60")
	}
	if len(t.PrivacyMasks) > 8 {
		return errors.New("at most 8 privacy_masks are allowed per camera")
	}
	for _, mask := range t.PrivacyMasks {
		if !mask.valid(1) {
			return errors.New("privacy mask rectangles must fit the source and have explicit positive sizes")
		}
	}
	return nil
}

// WithDefaults returns a copy so template validation never edits raw YAML.
func (c Composite) WithDefaults() Composite {
	if c.Columns == 0 {
		c.Columns = 2
	}
	if c.Width == 0 {
		c.Width = 1280
	}
	if c.Height == 0 {
		c.Height = 720
	}
	if c.FPS == 0 {
		c.FPS = 10
	}
	if c.BitrateKbps == 0 {
		c.BitrateKbps = 1500
	}
	return c
}

// Tile allows the older grid configuration to omit tile_transforms.
func (c Composite) Tile(index int) CompositeTile {
	if index < len(c.TileTransforms) {
		return c.TileTransforms[index].WithDefaults()
	}
	return CompositeTile{}.WithDefaults()
}

func (c Composite) Validate() error {
	c = c.WithDefaults()
	if len(c.Sources) < 2 || len(c.Sources) > 4 {
		return errors.New("sources must contain 2-4 camera ids")
	}
	if len(c.TileTransforms) != 0 && len(c.TileTransforms) != len(c.Sources) {
		return errors.New("tile_transforms must have one entry per source tile")
	}
	for _, id := range c.Sources {
		if !safeSIPToken.MatchString(id) {
			return errors.New("sources must contain valid camera ids")
		}
	}
	if c.AudioSource != "" && !slices.Contains(c.Sources, c.AudioSource) {
		return errors.New("audio_source must be empty or reference a camera used by the composite")
	}
	if c.Layout != "" && c.Layout != "grid" && c.Layout != "free" {
		return errors.New("layout must be grid or free")
	}
	privacyMasks := make(map[string][]CompositeRect)
	for i, transform := range c.TileTransforms {
		if err := transform.Validate(); err != nil {
			return fmt.Errorf("tile %d: %w", i+1, err)
		}
		id := c.Sources[i]
		if masks, ok := privacyMasks[id]; ok && !slices.Equal(masks, transform.PrivacyMasks) {
			return fmt.Errorf("tile %d: all tiles from the same camera must use the same privacy_masks", i+1)
		}
		privacyMasks[id] = transform.PrivacyMasks
	}
	if c.Layout != "free" && (c.Columns < 1 || c.Columns > len(c.Sources)) {
		return errors.New("columns must be between 1 and the camera count")
	}
	if c.Width < 64 || c.Height < 64 || c.Width > 1920 || c.Height > 1920 || c.Width%2 != 0 || c.Height%2 != 0 || c.Width*c.Height > 1920*1080 {
		return errors.New("width and height must be even, 64-1920 and at most 2073600 pixels in total")
	}
	if c.FPS < 1 || c.FPS > 30 || c.BitrateKbps < 64 || c.BitrateKbps > 20000 {
		return errors.New("fps must be 1-30 and bitrate_kbps must be 64-20000")
	}
	return nil
}

func (s *Source) hasOutput() bool {
	return len(s.Targets)+len(s.RTSPOutputs)+len(s.SRTOutputs)+len(s.WHIPOutputs)+len(s.VirtualChannels) != 0 || s.Recording.Configured()
}

func (s *Source) onlyVirtualChannels() bool {
	return len(s.VirtualChannels) > 0 && len(s.Targets) == 0 && len(s.RTSPOutputs) == 0 && len(s.SRTOutputs) == 0 && len(s.WHIPOutputs) == 0 && !s.Recording.Configured()
}

func (s *Source) hasFilteredOutput() bool {
	return len(s.VirtualChannels) > 0 || slices.ContainsFunc(s.Targets, func(t Platform) bool { return t.Filter != "" }) ||
		slices.ContainsFunc(s.RTSPOutputs, func(o RTSPOutput) bool { return o.Filter != "" }) ||
		slices.ContainsFunc(s.SRTOutputs, func(o SRTOutput) bool { return o.Filter != "" }) ||
		slices.ContainsFunc(s.WHIPOutputs, func(o WHIPOutput) bool { return o.Filter != "" })
}

// Only direct cameras are eligible, regardless of declaration order. This
// excludes cycles as well as chains of dependent decoders.
func (c *Config) compositeInputs() (map[string]bool, error) {
	if !slices.ContainsFunc(c.Sources, func(s Source) bool { return s.Composite != nil }) {
		return nil, nil
	}
	direct := make(map[string]bool, len(c.Sources))
	for _, s := range c.Sources {
		direct[s.ID] = s.Composite == nil && s.VirtualSource == nil
	}
	used := make(map[string]bool)
	for _, s := range c.Sources {
		if s.Composite == nil {
			continue
		}
		if s.URL != "" || s.BackupURL != "" || s.ONVIF != (ONVIFConfig{}) {
			return nil, fmt.Errorf("source %q composite cannot use url, backup_url or ONVIF", s.ID)
		}
		if err := s.Composite.Validate(); err != nil {
			return nil, fmt.Errorf("source %q composite: %w", s.ID, err)
		}
		// A downstream filter could hold the last slot while waiting for
		// its composite producer to acquire one from the same pool.
		if c.FilterMaxWorkers > 0 && s.hasFilteredOutput() {
			return nil, fmt.Errorf("source %q composite requires unfiltered outputs when filter_max_workers is set", s.ID)
		}
		for _, id := range s.Composite.Sources {
			if !direct[id] {
				return nil, fmt.Errorf("source %q composite input %q must reference a direct camera", s.ID, id)
			}
			used[id] = true
		}
	}
	return used, nil
}
