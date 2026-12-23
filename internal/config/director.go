package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DirectorScene is an explicitly selected layer scene. Permanent filter
// layers and scheduled privacy layers remain part of the rendition.
type DirectorScene struct {
	ID         string        `yaml:"id" json:"id"`
	Name       string        `yaml:"name,omitempty" json:"name,omitempty"`
	Audio      string        `yaml:"audio,omitempty" json:"audio,omitempty"`
	Priority   int           `yaml:"priority,omitempty" json:"priority"`
	CooldownMS int           `yaml:"cooldown_ms,omitempty" json:"cooldown_ms"`
	DebounceMS int           `yaml:"debounce_ms,omitempty" json:"debounce_ms"`
	Layers     []FilterLayer `yaml:"layers" json:"layers"`
}

func validateDirectorScenes(scenes []DirectorScene) error {
	if len(scenes) > 16 {
		return errors.New("filter supports up to 16 director scenes")
	}
	ids := make(map[string]bool, len(scenes))
	for _, scene := range scenes {
		if len(scene.ID) > 64 || scene.ID == "." || scene.ID == ".." || !safeSIPToken.MatchString(scene.ID) || ids[scene.ID] {
			return errors.New("director scenes require unique token IDs of 1-64 bytes")
		}
		ids[scene.ID] = true
		if len(scene.Name) > 128 || !utf8.ValidString(scene.Name) || strings.IndexFunc(scene.Name, unicode.IsControl) >= 0 {
			return errors.New("director scene name must be up to 128 UTF-8 bytes without control characters")
		}
		if scene.Audio != "camera" && scene.Audio != "mute" {
			return errors.New("director scene audio must be camera or mute")
		}
		if scene.Priority < -1000 || scene.Priority > 1000 || scene.CooldownMS < 0 || scene.CooldownMS > 600000 || scene.DebounceMS < 0 || scene.DebounceMS > 60000 {
			return errors.New("director scene priority or timing exceeds its limit")
		}
		if len(scene.Layers) == 0 {
			return errors.New("director scenes require at least one layer")
		}
		for i, layer := range scene.Layers {
			if err := validateLayer(layer); err != nil {
				return fmt.Errorf("director scene %q layer %d: %w", scene.ID, i+1, err)
			}
		}
	}
	return nil
}
