package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DirectorScene is a layer scene selected by a command, alert or schedule.
// Permanent filter layers and scheduled privacy layers remain in the rendition.
type DirectorScene struct {
	ID              string        `yaml:"id" json:"id"`
	Name            string        `yaml:"name,omitempty" json:"name,omitempty"`
	Audio           string        `yaml:"audio,omitempty" json:"audio,omitempty"`
	Priority        int           `yaml:"priority,omitempty" json:"priority"`
	CooldownMS      int           `yaml:"cooldown_ms,omitempty" json:"cooldown_ms"`
	DebounceMS      int           `yaml:"debounce_ms,omitempty" json:"debounce_ms"`
	TriggerAlerts   []string      `yaml:"trigger_alerts,omitempty" json:"trigger_alerts,omitempty"`
	TriggerSchedule *Schedule     `yaml:"trigger_schedule,omitempty" json:"trigger_schedule,omitempty"`
	Layers          []FilterLayer `yaml:"layers" json:"layers"`
}

func validateDirectorScenes(scenes []DirectorScene) error {
	if len(scenes) > 16 {
		return errors.New("filter supports up to 16 director scenes")
	}
	ids := make(map[string]bool, len(scenes))
	allowedAlerts := map[string]bool{"input_retry": true, "input_stalled": true, "keyframe_wait": true, "packet_loss": true, "queue_overflow": true, "registration_retry": true, "first_frame_wait": true, "output_stalled": true}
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
		if len(scene.TriggerAlerts) > len(allowedAlerts) {
			return errors.New("director scene has too many alert triggers")
		}
		seenAlerts := make(map[string]bool, len(scene.TriggerAlerts))
		for _, reason := range scene.TriggerAlerts {
			if !allowedAlerts[reason] || seenAlerts[reason] {
				return errors.New("director scene has an unknown or duplicate alert trigger")
			}
			seenAlerts[reason] = true
		}
		if scene.TriggerSchedule != nil {
			if _, err := CompileSchedule(*scene.TriggerSchedule); err != nil {
				return fmt.Errorf("director scene %q trigger schedule: %w", scene.ID, err)
			}
		}
		for i, layer := range scene.Layers {
			if err := validateLayer(layer); err != nil {
				return fmt.Errorf("director scene %q layer %d: %w", scene.ID, i+1, err)
			}
		}
	}
	return nil
}
