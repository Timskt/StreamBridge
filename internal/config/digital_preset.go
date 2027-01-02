package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DigitalPreset is reusable geometry only. A copy into a director scene is
// independent of later edits to the library, including deletion of a preset.
type DigitalPreset struct {
	ID     string `yaml:"id" json:"id"`
	Name   string `yaml:"name,omitempty" json:"name,omitempty"`
	X      int    `yaml:"x,omitempty" json:"x"`
	Y      int    `yaml:"y,omitempty" json:"y"`
	Width  int    `yaml:"width" json:"width"`
	Height int    `yaml:"height" json:"height"`
}

func validateDigitalPresets(presets []DigitalPreset) error {
	if len(presets) == 0 {
		return nil
	}
	if len(presets) > 128 {
		return errors.New("digital_presets supports up to 128 entries")
	}
	ids := make(map[string]bool, len(presets))
	for i, p := range presets {
		if len(p.ID) > 64 || p.ID == "." || p.ID == ".." || !safeSIPToken.MatchString(p.ID) || ids[p.ID] {
			return fmt.Errorf("digital_presets[%d] requires a unique token ID of 1-64 bytes", i)
		}
		ids[p.ID] = true
		if len(p.Name) > 128 || !utf8.ValidString(p.Name) || strings.IndexFunc(p.Name, unicode.IsControl) >= 0 {
			return fmt.Errorf("digital_presets[%d].name must be up to 128 UTF-8 bytes without control characters", i)
		}
		if err := validateLayer(FilterLayer{Type: "crop", X: p.X, Y: p.Y, Width: p.Width, Height: p.Height}); err != nil {
			return fmt.Errorf("digital_presets[%d]: %w", i, err)
		}
	}
	return nil
}
