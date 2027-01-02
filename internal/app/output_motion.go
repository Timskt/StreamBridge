//go:build !lite && !liteweb

package app

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

var (
	ErrOutputMotionBinding = errors.New("motion requires one enabled independent output")
	ErrOutputMotionConfig  = errors.New("motion configuration changed or was not applied")
)

type OutputMotionStatus struct {
	ID        string    `json:"id"`
	Output    string    `json:"output"`
	Path      string    `json:"path"`
	State     string    `json:"state"`
	ExpiresAt time.Time `json:"expires_at"`
}

// The engine's finite scene deadline and the encoder's coalesced media
// progress notifications are shared with ordinary Director activations.
type outputMotionState struct {
	id, output, path string
	expires          time.Time
	playback         config.MotionPlayback
}

func validMotionActivationID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && strings.IndexFunc(id, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_')
	}) < 0
}

func (g *Gateway) directOutputMotion(command DirectorCommand, expected *config.Config) (DirectorStatus, error) {
	if command.Source == "" || command.Filter == "" || command.Mode != "" || command.TTLSeconds != 0 ||
		command.Output == "" || !validMotionActivationID(command.ID) ||
		(command.Action == "motion_cancel") != (command.Scene == "") {
		return DirectorStatus{}, ErrSceneCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in, v := g.directorVariant(command.Source, command.Filter)
	if v == nil || g.cfg == nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	now := time.Now()
	if command.Action == "motion_cancel" {
		if v.expireOutputMotion(now) {
			v.refreshDirector(g, in, now)
		}
		if v.director != nil && v.director.motion != nil {
			if motion := v.director.motion; motion.output != command.Output || motion.id != command.ID {
				return DirectorStatus{}, ErrSceneConflict
			}
			v.stopOutputMotion(now, "cancelled")
		}
		v.refreshDirector(g, in, now)
		return v.directorStatus(now), nil
	}
	// Output indices select private remote endpoints. Match the endpoint and
	// template from the requested disk revision against the running configuration
	// under the lock that publishes reloads.
	if expected == nil || !sameMotionConfig(expected, g.cfg, command.Source, command.Filter) {
		return DirectorStatus{}, ErrOutputMotionConfig
	}
	wanted, bound := outputMotionBinding(expected, command.Source, command.Filter, command.Output)
	if !bound {
		return DirectorStatus{}, ErrOutputMotionBinding
	}
	if actual, found := outputMotionBinding(g.cfg, command.Source, command.Filter, command.Output); !found || !reflect.DeepEqual(wanted, actual) {
		return DirectorStatus{}, ErrOutputMotionConfig
	}
	index := slices.IndexFunc(v.spec.OutputMotions, func(path config.OutputMotion) bool { return path.ID == command.Scene })
	if index < 0 {
		return DirectorStatus{}, ErrSceneCommand
	}
	if v.director == nil {
		v.director = &directorState{engine: automation.NewDefaultDirector()}
	}
	if v.expireOutputMotion(now) {
		v.refreshDirector(g, in, now)
	}
	for _, event := range slices.Backward(v.director.events) {
		if event.Action != "motion_stop" || event.ID != command.ID {
			continue
		}
		if event.Output != command.Output || event.Scene != command.Scene {
			return DirectorStatus{}, ErrSceneConflict
		}
		return v.directorStatus(now), nil
	}
	if motion := v.director.motion; motion != nil {
		if motion.output != command.Output || motion.path != command.Scene || motion.id != command.ID {
			return DirectorStatus{}, ErrSceneConflict
		}
	} else {
		path := v.spec.OutputMotions[index]
		v.appearanceEpoch++
		v.director.motion = &outputMotionState{id: command.ID, output: command.Output, path: path.ID,
			expires:  now.Add(time.Duration(path.Track.DurationMS())*time.Millisecond + appearanceStartupLimit),
			playback: config.MotionPlayback{MotionTrack: path.Track, Epoch: v.appearanceEpoch}}
		v.director.record(DirectorEvent{Time: now, Action: "motion_start", ID: command.ID, Scene: path.ID, Output: command.Output, Result: "applied"})
	}
	v.refreshDirector(g, in, now)
	return v.directorStatus(now), nil
}

func (v *variant) expireOutputMotion(now time.Time) bool {
	if v.director == nil || v.director.motion == nil {
		return false
	}
	motion := v.director.motion
	_, finished := v.processing.MotionProgress(motion.playback.Epoch)
	if finished {
		v.stopOutputMotion(now, "completed")
	} else if !now.Before(motion.expires) {
		v.stopOutputMotion(now, "timeout")
	} else {
		return false
	}
	return true
}

func (v *variant) stopOutputMotion(now time.Time, reason string) {
	motion := v.director.motion
	v.director.motion = nil
	v.director.record(DirectorEvent{Time: now, Action: "motion_stop", ID: motion.id, Scene: motion.path, Output: motion.output, Result: reason})
}

func (v *variant) outputMotionStatus() *OutputMotionStatus {
	motion := v.director.motion
	if motion == nil {
		return nil
	}
	state := "waiting_keyframe"
	worker, first := v.processing.RenderState()
	if !v.output.Active() {
		state = "idle"
	} else if worker == "queued" || worker == "retrying" || worker == "standby" {
		state = worker
	} else if started, _ := v.processing.MotionProgress(motion.playback.Epoch); started && first {
		state = "playing"
	}
	return &OutputMotionStatus{ID: motion.id, Output: motion.output, Path: motion.path, State: state, ExpiresAt: motion.expires}
}

// Compare the applied and pending bindings while the same Gateway lock used
// for motion commands is held. Stop and flush before publishing new routes,
// including a new subscriber that reuses the old rendition's fanout.
func (g *Gateway) cancelChangedOutputMotions(next *config.Config, now time.Time) {
	if g.cfg == nil {
		return
	}
	for _, in := range g.inputs {
		for _, v := range in.variants {
			if v.director == nil || v.director.motion == nil {
				continue
			}
			motion := v.director.motion
			sourceID, filterID := in.cfg.ID, v.spec.ID
			previous, wasBound := outputMotionBinding(g.cfg, sourceID, filterID, motion.output)
			binding, stillBound := outputMotionBinding(next, sourceID, filterID, motion.output)
			if wasBound && stillBound && reflect.DeepEqual(previous, binding) && sameMotionConfig(g.cfg, next, sourceID, filterID) {
				continue
			}
			v.stopOutputMotion(now, "config_changed")
			v.refreshDirector(g, in, now)
		}
	}
}

func sameMotionConfig(previous, next *config.Config, sourceID, filterID string) bool {
	previousSource := slices.IndexFunc(previous.Sources, func(source config.Source) bool { return source.ID == sourceID })
	nextSource := slices.IndexFunc(next.Sources, func(source config.Source) bool { return source.ID == sourceID })
	if previousSource < 0 || nextSource < 0 || !reflect.DeepEqual(inputSettings(previous.Sources[previousSource]), inputSettings(next.Sources[nextSource])) {
		return false
	}
	previousFilter := slices.IndexFunc(previous.Filters, func(filter config.Filter) bool { return filter.ID == filterID })
	nextFilter := slices.IndexFunc(next.Filters, func(filter config.Filter) bool { return filter.ID == filterID })
	return previousFilter >= 0 && nextFilter >= 0 && reflect.DeepEqual(previous.Filters[previousFilter], next.Filters[nextFilter])
}

// All configured siblings count, including paused outputs. That way enabling
// a sibling can never subscribe it to an already moving rendition. Check the
// exact endpoint token as well as the one-to-one template binding.
func outputMotionBinding(cfg *config.Config, sourceID, filterID, outputKey string) (any, bool) {
	index := slices.IndexFunc(cfg.Sources, func(source config.Source) bool { return source.ID == sourceID })
	if index < 0 || cfg.Sources[index].Disabled || filterID == "" {
		return nil, false
	}
	source := cfg.Sources[index]
	var selected any
	count := 0
	consider := func(filterIDForOutput, key string, enabled bool, endpoint any) {
		if filterID != filterIDForOutput {
			return
		}
		count++
		if enabled && key == outputKey {
			selected = endpoint
		}
	}
	for _, output := range source.Targets {
		consider(output.Filter, "gb:"+output.ID, !output.Disabled, output)
	}
	for i, output := range source.RTSPOutputs {
		// Paths and local target IDs are public. Remote output URLs can
		// contain secrets, so use the currently applied ordinal for them.
		key := "rtsp:" + output.Path
		if output.Path == "" {
			key = "publish:" + strconv.Itoa(i)
		}
		consider(output.Filter, key, !output.Disabled, output)
	}
	for i, output := range source.SRTOutputs {
		consider(output.Filter, "srt:"+strconv.Itoa(i), !output.Disabled, output)
	}
	for i, output := range source.WHIPOutputs {
		consider(output.Filter, "whip:"+strconv.Itoa(i), !output.Disabled, output)
	}
	for _, channel := range cfg.Sources {
		for id, name := range channel.VirtualSource.LiveInputs() {
			if id == sourceID && name == filterID {
				return nil, false
			}
		}
	}
	return selected, count == 1 && selected != nil
}
