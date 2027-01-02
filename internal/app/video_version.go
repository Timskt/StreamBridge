//go:build !lite && !liteweb

package app

import (
	"reflect"
	"slices"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

// A validated template has at most one enabled video. Keep only that file's
// name and activation identity, never the previous config or its media bytes.
type videoVersionPin struct {
	file string
	videoActivation
}

type videoActivation struct {
	epoch       uint64 // appearance trigger, including a restarted rule
	action      string // explicit timed director action
	activatedAt time.Time
}

func (v *variant) timedSceneVideo(layers []config.FilterLayer, action automation.DirectorActivation) []config.FilterLayer {
	for i, layer := range layers {
		if layer.Disabled || layer.Type != "video" || layer.VideoLoop || layer.PlaybackEpoch != 0 {
			continue
		}
		identity := videoActivation{action: action.ID, activatedAt: action.ActivatedAt}
		d := v.director
		if d.videoAction != identity {
			d.videoAction, d.videoEpoch = identity, v.newAppearanceEpoch()
		}
		layers = slices.Clone(layers)
		layers[i].PlaybackEpoch = d.videoEpoch
		break
	}
	return layers
}

func (v *variant) pinnedVideoFile() string {
	if v.director == nil || v.director.videoPin == nil {
		return ""
	}
	pin := v.director.videoPin
	if v.videoActivationCompleted(pin.videoActivation) {
		return ""
	}
	return pin.file
}

func (v *variant) videoActivationCompleted(owner videoActivation) bool {
	epoch := owner.epoch
	if owner == v.director.videoAction {
		epoch = v.director.videoEpoch
	}
	_, completed := v.processing.VideoProgress(epoch)
	return completed
}

// Scope includes template and scene rules as well as the layer's own rule.
// Look at all actions, since a higher priority scene can temporarily hide an
// insertion without ending it. A permanent video follows edits immediately.
func (v *variant) videoActivation(spec config.Filter, current automation.DirectorSnapshot) (string, videoActivation) {
	find := func(layers []config.FilterLayer, parent *config.AppearanceRule, scene string) (string, videoActivation) {
		for _, layer := range layers {
			if layer.Disabled || layer.Type != "video" {
				continue
			}
			var owner videoActivation
			for _, rule := range [...]*config.AppearanceRule{layer.Appearance, parent} {
				s := v.appearance(rule)
				if s == nil || !s.active || rule.Mode == "always" ||
					rule.Playback == "" && s.until.IsZero() && s.windowEnd.IsZero() && s.variableExpires.IsZero() {
					continue
				}
				if owner.epoch == 0 || rule.Playback != "" {
					owner.epoch = s.epoch
				}
			}
			if owner.epoch == 0 && scene != "" {
				for _, a := range current.Active {
					if a.SceneID == scene && !a.ExpiresAt.IsZero() {
						owner.action, owner.activatedAt = a.ID, a.ActivatedAt
						break
					}
				}
			}
			return layer.File, owner
		}
		return "", videoActivation{}
	}
	if name, owner := find(spec.Layers, spec.Appearance, ""); name != "" {
		return name, owner
	}
	for _, scene := range spec.Scenes {
		if name, owner := find(scene.Layers, spec.Appearance, ""); name != "" {
			return name, owner
		}
	}
	for _, scene := range spec.DirectorScenes {
		if name, owner := find(scene.Layers, scene.Appearance, scene.ID); name != "" {
			return name, owner
		}
	}
	return "", videoActivation{}
}

// A normal change of the selected file is an explicit edit. Only a controlled
// version replacement (including a selective fork) defers that file change.
// Compare adjacent revisions, even if the original has aged out of history.
func (v *variant) pinVideoVersion(previous, next *config.Config, spec config.Filter, now time.Time) bool {
	if v.director == nil || v.done == nil {
		return false
	}
	d := v.director
	current := d.engine.Snapshot(now)
	oldFile, oldOwner := v.videoActivation(v.spec, current)
	newFile, owner := v.videoActivation(spec, current)
	if oldOwner != owner || owner == (videoActivation{}) || v.spec.ID != spec.ID || v.videoActivationCompleted(owner) {
		d.videoPin = nil
		return false
	}
	if newFile == oldFile {
		return false
	}
	if previous == nil || next == nil || (previous.AssetVersionFamily(oldFile) != next.AssetVersionFamily(newFile) && !next.AssetVersionSuccessor(oldFile, newFile)) {
		d.videoPin = nil
		return false
	}
	if d.videoPin == nil || d.videoPin.videoActivation != owner {
		d.videoPin = &videoVersionPin{file: oldFile, videoActivation: owner}
	}
	if v.detections == nil {
		return true
	}
	// Keep an in-flight detection and its timer only on a file-only edit.
	// For other edits, normal validation of the new geometry still applies.
	copy := spec
	copy.Layers = replaceVideoFile(copy.Layers, oldFile)
	copy.Scenes = slices.Clone(copy.Scenes)
	for i := range copy.Scenes {
		copy.Scenes[i].Layers = replaceVideoFile(copy.Scenes[i].Layers, oldFile)
	}
	copy.DirectorScenes = slices.Clone(copy.DirectorScenes)
	for i := range copy.DirectorScenes {
		copy.DirectorScenes[i].Layers = replaceVideoFile(copy.DirectorScenes[i].Layers, oldFile)
	}
	return reflect.DeepEqual(v.spec, copy)
}

func replaceVideoFile(layers []config.FilterLayer, file string) []config.FilterLayer {
	for i, layer := range layers {
		if !layer.Disabled && layer.Type == "video" && layer.File != file {
			layers = slices.Clone(layers)
			layers[i].File = file
			break
		}
	}
	return layers
}

// Called after arbitration and gating. Never transplant the old layer list:
// audio edits, privacy masks and other changes must still apply immediately.
func (v *variant) applyVideoPin(effective *config.Filter, current automation.DirectorSnapshot) {
	pin := v.director.videoPin
	if pin == nil {
		return
	}
	if _, owner := v.videoActivation(v.spec, current); owner != pin.videoActivation || v.videoActivationCompleted(owner) {
		v.director.videoPin = nil
		return
	}
	effective.Layers = replaceVideoFile(effective.Layers, pin.file)
}
