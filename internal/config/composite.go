package config

import (
	"errors"
	"fmt"
	"slices"
)

// Composite lays out direct camera inputs in row-major order. Width and
// Height describe the complete H.264 picture, including any letterboxing.
type Composite struct {
	Sources     []string `yaml:"sources" json:"sources"`
	Columns     int      `yaml:"columns,omitempty" json:"columns"`
	Width       int      `yaml:"width,omitempty" json:"width"`
	Height      int      `yaml:"height,omitempty" json:"height"`
	FPS         int      `yaml:"fps,omitempty" json:"fps"`
	BitrateKbps int      `yaml:"bitrate_kbps,omitempty" json:"bitrate_kbps"`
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

func (c Composite) Validate() error {
	c = c.WithDefaults()
	if len(c.Sources) < 2 || len(c.Sources) > 4 {
		return errors.New("sources must contain 2-4 camera ids")
	}
	for i, id := range c.Sources {
		if !safeSIPToken.MatchString(id) || slices.Contains(c.Sources[:i], id) {
			return errors.New("sources must contain distinct camera ids")
		}
	}
	if c.Columns < 1 || c.Columns > len(c.Sources) {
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
	return len(s.Targets)+len(s.RTSPOutputs)+len(s.SRTOutputs)+len(s.WHIPOutputs) != 0 || s.Recording.Enabled()
}

func (s *Source) hasFilteredOutput() bool {
	return slices.ContainsFunc(s.Targets, func(t Platform) bool { return t.Filter != "" }) ||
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
		direct[s.ID] = s.Composite == nil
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
