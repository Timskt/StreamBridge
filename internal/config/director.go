package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DirectorScene is a layer scene selected by a command, alert or schedule.
// Permanent filter layers and scheduled privacy layers remain in the rendition.
type DirectorScene struct {
	Appearance      *AppearanceRule   `yaml:"appearance,omitempty" json:"appearance,omitempty"`
	ID              string            `yaml:"id" json:"id"`
	Name            string            `yaml:"name,omitempty" json:"name,omitempty"`
	Audio           string            `yaml:"audio,omitempty" json:"audio,omitempty"`
	Priority        int               `yaml:"priority,omitempty" json:"priority"`
	CooldownMS      int               `yaml:"cooldown_ms,omitempty" json:"cooldown_ms"`
	DebounceMS      int               `yaml:"debounce_ms,omitempty" json:"debounce_ms"`
	TriggerAlerts   []string          `yaml:"trigger_alerts,omitempty" json:"trigger_alerts,omitempty"`
	TriggerSchedule *Schedule         `yaml:"trigger_schedule,omitempty" json:"trigger_schedule,omitempty"`
	Layers          []FilterLayer     `yaml:"layers" json:"layers"`
	Hotspots        []DirectorHotspot `yaml:"hotspots,omitempty" json:"hotspots,omitempty"`
}

// DirectorHotspot is a browser-only interaction region over a scene preview.
// It is not a video layer and is never rendered into an encoded stream.
type DirectorHotspot struct {
	ID             string  `yaml:"id" json:"id"`
	Label          string  `yaml:"label" json:"label"`
	XPercent       float64 `yaml:"x_percent" json:"x_percent"`
	YPercent       float64 `yaml:"y_percent" json:"y_percent"`
	WidthPercent   float64 `yaml:"width_percent" json:"width_percent"`
	HeightPercent  float64 `yaml:"height_percent" json:"height_percent"`
	Action         string  `yaml:"action" json:"action"`
	TargetScene    string  `yaml:"target_scene,omitempty" json:"target_scene,omitempty"`
	WorkflowNodeID string  `yaml:"workflow_node_id,omitempty" json:"workflow_node_id,omitempty"`
}

func validSceneAudio(mode string) bool {
	return mode == "camera" || mode == "mute" || mode == "asset" || mode == "mix"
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
		if !validSceneAudio(scene.Audio) {
			return errors.New("director scene audio must be camera, mute, asset or mix")
		}
		if (scene.Audio == "asset" || scene.Audio == "mix") && !slices.ContainsFunc(scene.Layers, func(layer FilterLayer) bool {
			return layer.Type == "video" && !layer.Disabled
		}) {
			return errors.New("asset and mix audio require an enabled video layer in the same director scene")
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
		if len(scene.Hotspots) > 16 {
			return errors.New("director scenes support up to 16 browser hotspots")
		}
		hotspotIDs := make(map[string]bool, len(scene.Hotspots))
		for index, hotspot := range scene.Hotspots {
			if len(hotspot.ID) > 64 || !safeSIPToken.MatchString(hotspot.ID) || hotspotIDs[hotspot.ID] {
				return errors.New("director hotspots require unique token IDs of 1-64 bytes")
			}
			hotspotIDs[hotspot.ID] = true
			if len(hotspot.Label) == 0 || len(hotspot.Label) > 64 || !utf8.ValidString(hotspot.Label) || strings.IndexFunc(hotspot.Label, unicode.IsControl) >= 0 {
				return errors.New("director hotspot label must be 1-64 UTF-8 bytes without control characters")
			}
			percentages := []float64{hotspot.XPercent, hotspot.YPercent, hotspot.WidthPercent, hotspot.HeightPercent}
			if math.IsNaN(hotspot.XPercent) || math.IsInf(hotspot.XPercent, 0) || math.IsNaN(hotspot.YPercent) || math.IsInf(hotspot.YPercent, 0) ||
				math.IsNaN(hotspot.WidthPercent) || math.IsInf(hotspot.WidthPercent, 0) || math.IsNaN(hotspot.HeightPercent) || math.IsInf(hotspot.HeightPercent, 0) {
				return errors.New("director hotspot geometry must use finite percentages")
			}
			for _, percentage := range percentages {
				if percentage < 0 || percentage > 100 {
					return errors.New("director hotspot geometry percentages must be 0-100")
				}
			}
			if hotspot.WidthPercent <= 0 || hotspot.HeightPercent <= 0 || hotspot.XPercent+hotspot.WidthPercent > 100 || hotspot.YPercent+hotspot.HeightPercent > 100 {
				return errors.New("director hotspot must have positive dimensions inside the preview")
			}
			switch hotspot.Action {
			case "scene":
				if hotspot.WorkflowNodeID != "" || !slices.ContainsFunc(scenes, func(candidate DirectorScene) bool {
					return candidate.ID == hotspot.TargetScene
				}) {
					return errors.New("scene hotspots must target a configured director scene")
				}
			case "workflow":
				workflowID := strings.TrimPrefix(hotspot.WorkflowNodeID, "graph.")
				if hotspot.TargetScene != "" || len(workflowID) == 0 || len(workflowID) > 48 || !safeSIPToken.MatchString(workflowID) {
					return errors.New("workflow hotspots must target a valid workflow node ID")
				}
			default:
				return errors.New("director hotspot action must be scene or workflow")
			}
			for _, other := range scene.Hotspots[:index] {
				disjoint := hotspot.XPercent+hotspot.WidthPercent <= other.XPercent || other.XPercent+other.WidthPercent <= hotspot.XPercent ||
					hotspot.YPercent+hotspot.HeightPercent <= other.YPercent || other.YPercent+other.HeightPercent <= hotspot.YPercent
				if !disjoint {
					return errors.New("director browser hotspots cannot overlap")
				}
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
