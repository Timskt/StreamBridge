//go:build !lite && !liteweb

package app

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

var (
	ErrSceneCommand     = errors.New("invalid scene director command")
	ErrSceneUnavailable = errors.New("scene director rendition is unavailable")
	ErrSceneConflict    = errors.New("scene is already active under a different activation")
	ErrSceneRevision    = errors.New("scene configuration changed or was not applied")
)

// DirectorCommand selects only scenes in the active, validated configuration.
// Its ID identifies a trigger for idempotent retry, cancellation and renewal.
type DirectorCommand struct {
	Source     string `json:"source"`
	Filter     string `json:"filter"`
	Action     string `json:"action"`
	ID         string `json:"id,omitempty"`
	Scene      string `json:"scene,omitempty"`
	Mode       string `json:"mode,omitempty"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
	Output     string `json:"output,omitempty"`
}

type DirectorEntry struct {
	ID          string     `json:"id"`
	Scene       string     `json:"scene"`
	Mode        string     `json:"mode"`
	Priority    int        `json:"priority"`
	ActivatedAt *time.Time `json:"activated_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ReadyAt     *time.Time `json:"ready_at,omitempty"`
}

type DirectorEvent struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"`
	ID     string    `json:"id,omitempty"`
	Scene  string    `json:"scene,omitempty"`
	Mode   string    `json:"mode,omitempty"`
	Output string    `json:"output,omitempty"`
	Result string    `json:"result"`
}

type DirectorStatus struct {
	Cruise       *DigitalCruiseStatus `json:"cruise,omitempty"`
	Motion       *OutputMotionStatus  `json:"motion,omitempty"`
	Configured   bool                 `json:"configured"`
	Scene        string               `json:"scene"`
	Activation   string               `json:"activation"`
	Mode         string               `json:"mode"`
	State        string               `json:"state"`
	RestoreScene string               `json:"restore_scene"`
	Overlays     []DirectorEntry      `json:"overlays"`
	Active       []DirectorEntry      `json:"active"`
	Pending      []DirectorEntry      `json:"pending"`
	NextChange   *time.Time           `json:"next_change,omitempty"`
	Events       []DirectorEvent      `json:"events"`
	Appearances  []AppearanceStatus   `json:"appearances,omitempty"`
}

// Protected by Gateway.mu. The arbiter itself owns no workers. A rendition
// needs at most one timer for its next debounce, expiry or cooldown deadline.
type directorState struct {
	engine        *automation.Director
	liveClock     *media.DeliveryClock
	cruise        *digitalCruiseState
	motion        *outputMotionState
	videoPin      *videoVersionPin
	videoAction   videoActivation
	videoEpoch    uint64
	alertWanted   map[string]bool
	alertStopped  map[string]bool
	alertRetryAt  map[string]time.Time
	alertRejected map[string]bool
	alertRetries  map[string]uint8
	schedules     map[string]*directorScheduleState
	timer         *time.Timer
	deadline      time.Time
	epoch         uint64
	events        []DirectorEvent
}

func (g *Gateway) hasSceneTriggers() bool {
	if g.cfg == nil {
		return false
	}
	for _, filter := range g.cfg.Filters {
		for _, scene := range filter.DirectorScenes {
			if len(scene.TriggerAlerts) > 0 || scene.TriggerSchedule != nil {
				return true
			}
		}
	}
	return false
}

// Compile policy and appearance changes together. Existing activations and
// timers belong to the running revision until the route preflight succeeds.
func (v *variant) prepareDirector(g *Gateway, scope appearanceCheckpointScope, spec config.Filter) (func(time.Time), error) {
	rules := spec.AppearanceByID()
	director := v.director
	if director == nil {
		if len(rules) == 0 {
			return nil, nil
		}
		director = &directorState{engine: automation.NewDefaultDirector()}
	}
	policies := make([]automation.DirectorPolicy, 0, len(spec.DirectorScenes))
	alerts := make(map[string]bool, len(spec.DirectorScenes))
	for _, scene := range spec.DirectorScenes {
		policies = append(policies, automation.DirectorPolicy{SceneID: scene.ID, Priority: scene.Priority,
			Cooldown: time.Duration(scene.CooldownMS) * time.Millisecond,
			Debounce: time.Duration(scene.DebounceMS) * time.Millisecond})
		alerts[scene.ID] = len(scene.TriggerAlerts) > 0
	}
	applyPolicies, err := director.engine.PrepareReconfigure(policies)
	if err != nil {
		return nil, err
	}
	applyRules, err := v.prepareAppearances(g, scope, spec, rules)
	if err != nil {
		return nil, err
	}
	return func(now time.Time) {
		v.director = director
		applyPolicies(now)
		for sceneID := range director.alertWanted {
			if !alerts[sceneID] {
				_, _ = director.engine.Cancel("fault-"+sceneID, now)
				delete(director.alertWanted, sceneID)
				delete(director.alertStopped, sceneID)
				delete(director.alertRetryAt, sceneID)
				delete(director.alertRejected, sceneID)
				delete(director.alertRetries, sceneID)
			}
		}
		applyRules(now)
	}, nil
}

// Caller holds Gateway.mu. Existing sampled alerts reconcile configured fault
// scenes without another worker or timer per rule.
func (g *Gateway) syncAlertScenes(alerts []status.Alert, now time.Time) {
	for sourceID, in := range g.inputs {
		if in.ctx.Err() != nil {
			continue
		}
		for _, variant := range in.variants {
			changed := false
			for _, scene := range variant.spec.DirectorScenes {
				if len(scene.TriggerAlerts) == 0 {
					continue
				}
				wanted := false
				for _, alert := range alerts {
					if alert.Source == sourceID && slices.Contains(scene.TriggerAlerts, alert.Reason) {
						wanted = true
						break
					}
				}
				director := variant.director
				if wanted && director != nil && director.alertWanted[scene.ID] {
					if director.alertStopped[scene.ID] || director.alertRetryAt[scene.ID].IsZero() || now.Before(director.alertRetryAt[scene.ID]) {
						continue
					}
				} else if wanted == (director != nil && director.alertWanted[scene.ID]) {
					continue
				}
				id := "fault-" + scene.ID
				if variant.director == nil {
					variant.director = &directorState{engine: automation.NewDefaultDirector()}
				}
				director = variant.director
				if director.alertWanted == nil {
					director.alertWanted = make(map[string]bool)
					director.alertStopped = make(map[string]bool)
					director.alertRetryAt = make(map[string]time.Time)
					director.alertRejected = make(map[string]bool)
					director.alertRetries = make(map[string]uint8)
				}
				if wanted {
					first := !director.alertWanted[scene.ID]
					current := director.engine.Snapshot(now)
					var triggerErr error
					for _, group := range [][]automation.DirectorActivation{current.Active, current.Pending} {
						for _, action := range group {
							if action.SceneID == scene.ID && action.ID != id {
								triggerErr = ErrSceneConflict
							}
						}
					}
					if triggerErr == nil {
						_, triggerErr = director.engine.Trigger(automation.DirectorAction{
							ID: id, SceneID: scene.ID, Mode: automation.DirectorFault, Priority: scene.Priority,
							Cooldown: time.Duration(scene.CooldownMS) * time.Millisecond,
							Debounce: time.Duration(scene.DebounceMS) * time.Millisecond,
						}, now)
					}
					director.alertWanted[scene.ID] = true
					result := "applied"
					if triggerErr != nil {
						result = "rejected"
					}
					if triggerErr == automation.ErrDirectorCooldown {
						director.alertRetryAt[scene.ID] = director.engine.Snapshot(now).NextDeadline
					} else if triggerErr != nil {
						director.alertRetries[scene.ID]++
						if director.alertRetries[scene.ID] <= 3 {
							director.alertRetryAt[scene.ID] = now.Add(5 * time.Second)
						} else {
							director.alertStopped[scene.ID] = true
						}
					} else {
						director.alertRetries[scene.ID] = 0
						delete(director.alertRetryAt, scene.ID)
					}
					rejected := triggerErr != nil
					if first || director.alertRejected[scene.ID] != rejected {
						director.record(DirectorEvent{Time: now, Action: "alert_trigger", ID: id, Scene: scene.ID, Mode: "fault", Result: result})
					}
					director.alertRejected[scene.ID] = rejected
				} else {
					_, _ = director.engine.Cancel(id, now)
					delete(director.alertWanted, scene.ID)
					delete(director.alertStopped, scene.ID)
					delete(director.alertRetryAt, scene.ID)
					delete(director.alertRejected, scene.ID)
					delete(director.alertRetries, scene.ID)
					director.record(DirectorEvent{Time: now, Action: "alert_clear", ID: id, Scene: scene.ID, Mode: "fault", Result: "applied"})
				}
				changed = true
			}
			if changed {
				variant.refreshDirector(g, in, now)
			}
		}
	}
}

func (d *directorState) cancelAlertActivation(id string) {
	for sceneID, wanted := range d.alertWanted {
		if wanted && id == "fault-"+sceneID {
			d.alertStopped[sceneID] = true
			d.alertRetryAt[sceneID] = time.Time{}
			return
		}
	}
}

func (v *variant) discardDirector() {
	if v.director != nil && v.director.timer != nil {
		v.director.timer.Stop()
	}
	if v.director != nil && v.output != nil {
		v.output.TrackDeliveries(false)
	}
	v.director = nil
}

func (v *variant) effectiveSpec(now time.Time) config.Filter {
	spec := v.spec
	for _, state := range v.appearances {
		state.rendered = false
	}
	template := v.appearance(spec.Appearance)
	spec.Appearance = nil
	spec.Layers = v.appearanceLayers(spec.Layers, template, nil, true, false)
	if v.detections != nil {
		spec = withDetections(spec, v.detections.boxes)
	}
	spec.DirectorScenes = nil
	spec.OutputMotions = nil
	if v.director == nil {
		return spec
	}
	if motion := v.director.motion; motion != nil {
		spec.Motion = &motion.playback
	}
	current := v.director.engine.Snapshot(now)
	appendScene := func(id string, primary bool, action *automation.DirectorActivation) {
		automatic := action != nil && strings.HasPrefix(action.ID, appearanceScenePrefix)
		for _, scene := range v.spec.DirectorScenes {
			if scene.ID == id {
				layers := v.appearanceLayers(scene.Layers, nil, v.appearance(scene.Appearance), true, automatic && scene.Appearance == nil)
				if action != nil && !automatic && !action.ExpiresAt.IsZero() {
					layers = v.timedSceneVideo(layers, *action)
				}
				if !slices.ContainsFunc(layers, func(layer config.FilterLayer) bool { return !layer.Disabled }) {
					return
				}
				spec.Layers = append(slices.Clip(spec.Layers), layers...)
				if primary || spec.DirectorAudio == "" {
					audio := scene.Audio
					if (audio == "asset" || audio == "mix") && !slices.ContainsFunc(layers, func(layer config.FilterLayer) bool {
						return layer.Type == "video" && !layer.Disabled
					}) {
						// A gated video may be absent in a manually activated scene.
						// Keep the base audio policy until the asset actually appears.
						audio = ""
					}
					spec.DirectorAudio = audio
					if audio == "camera" || audio == "mute" {
						spec.Mute = audio == "mute"
					}
				}
				return
			}
		}
	}
	if current.Scene != nil {
		appendScene(current.Scene.SceneID, true, current.Scene)
	} else if cruise := v.director.cruise; cruise != nil && !cruise.suppressed(current) {
		appendScene(cruise.preset(), true, nil)
	}
	for _, overlay := range current.Overlays {
		appendScene(overlay.SceneID, false, &overlay)
	}
	if len(v.appearanceWindows) > 0 {
		// Keep scheduled layers after the director layers, as FilterPlan.At
		// does for unconditioned filters. Resolve them here so encoder input
		// and rule status change on the same schedule boundary.
		spec.Layers = slices.Clip(spec.Layers)
		for i, scene := range spec.Scenes {
			if !v.appearanceWindows[i].ActiveAt(now) {
				continue
			}
			layers := v.appearanceLayers(scene.Layers, template, nil, true, false)
			for _, layer := range layers {
				if !layer.Disabled {
					spec.Layers = append(spec.Layers, layer)
				}
			}
		}
		spec.Scenes = nil
	}
	v.applyVideoPin(&spec, current)
	if afterVideo, completed := v.processing.AfterVideo(spec); completed {
		v.director.videoPin = nil
		return afterVideo
	}
	return spec
}

// DirectScene operates on one source/template branch shared by its outputs.
// It retains the output fanout, SIP dialogs and RTSP routes during a change.
func (g *Gateway) DirectScene(command DirectorCommand) (DirectorStatus, error) {
	if command.Action == "motion_start" || command.Action == "motion_cancel" || command.Output != "" {
		return DirectorStatus{}, ErrSceneCommand
	}
	return g.directSceneCommand(command, nil)
}

// DirectEditorScene is available only through the authenticated operator
// endpoint. External workflow and MQTT actions use DirectScene, so an
// existing scene permission cannot be repurposed to control a live output.
func (g *Gateway) DirectEditorScene(command DirectorCommand, expected *config.Config) (DirectorStatus, error) {
	if command.Action == "motion_start" || command.Action == "motion_cancel" {
		if g == nil {
			return DirectorStatus{}, ErrSceneUnavailable
		}
		return g.directOutputMotion(command, expected)
	}
	return g.directSceneCommand(command, expected)
}

// Check the destination and its template under the lock that publishes reloads.
// A virtual channel's rendition ID differs from its configured template ID.
func sameSceneRevision(expected, applied *config.Config, command DirectorCommand) bool {
	if applied == nil || !slices.Equal(expected.DigitalPresets, applied.DigitalPresets) {
		return false
	}
	sourceID, channelID, virtual := strings.Cut(command.Source, "#")
	source := programSource(expected, sourceID)
	if source == nil || !reflect.DeepEqual(source, programSource(applied, sourceID)) {
		return false
	}
	template := command.Filter
	if virtual {
		index := slices.IndexFunc(source.VirtualChannels, func(c config.VirtualChannel) bool { return c.ID == channelID })
		if index < 0 {
			return false
		}
		template = source.VirtualChannels[index].Filter
	}
	return sameProgramPreviewInput(expected, applied, sourceID, template)
}

func (g *Gateway) directSceneCommand(command DirectorCommand, expected *config.Config) (DirectorStatus, error) {
	if Lite || g == nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	if command.Source == "" || command.Filter == "" || command.TTLSeconds < 0 || command.TTLSeconds > 3600 {
		return DirectorStatus{}, ErrSceneCommand
	}
	if command.Output != "" {
		return DirectorStatus{}, ErrSceneCommand
	}
	switch command.Action {
	case "status":
		if command.ID != "" || command.Scene != "" || command.Mode != "" || command.TTLSeconds != 0 {
			return DirectorStatus{}, ErrSceneCommand
		}
	case "trigger":
		if command.ID == "" || command.Scene == "" || strings.HasPrefix(command.ID, appearanceScenePrefix) {
			return DirectorStatus{}, ErrSceneCommand
		}
	case "cancel":
		if command.ID == "" || command.Scene != "" || command.Mode != "" || command.TTLSeconds != 0 || strings.HasPrefix(command.ID, appearanceScenePrefix) {
			return DirectorStatus{}, ErrSceneCommand
		}
	case "renew":
		if command.ID == "" || command.Scene != "" || command.Mode != "" || command.TTLSeconds == 0 || strings.HasPrefix(command.ID, appearanceScenePrefix) {
			return DirectorStatus{}, ErrSceneCommand
		}
	default:
		return DirectorStatus{}, ErrSceneCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if expected != nil && !sameSceneRevision(expected, g.cfg, command) {
		return DirectorStatus{}, ErrSceneRevision
	}
	in, v := g.directorVariant(command.Source, command.Filter)
	if v == nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	now := time.Now()
	if command.Action == "status" {
		v.refreshDirector(g, in, now)
		return v.directorStatus(now), nil
	}
	if v.director == nil {
		v.director = &directorState{engine: automation.NewDefaultDirector()}
	}
	return v.directScene(g, in, command, now)
}

// Caller holds Gateway.mu. Match a virtual or shared source rendition by its
// validated template ID, including the crop added by a virtual channel.
func (g *Gateway) directorVariant(source, filter string) (*input, *variant) {
	sourceID, virtualID, isVirtual := strings.Cut(source, "#")
	in := g.inputs[sourceID]
	if in == nil || in.cfg.Disabled || in.ctx.Err() != nil {
		return nil, nil
	}
	var v *variant
	if isVirtual {
		in.virtualMu.RLock()
		v = in.virtuals[virtualID]
		in.virtualMu.RUnlock()
	} else {
		v = in.variants[filter]
	}
	if v == nil || v.ctx.Err() != nil || v.spec.ID != filter {
		return nil, nil
	}
	return in, v
}

func (v *variant) directScene(g *Gateway, in *input, command DirectorCommand, now time.Time) (DirectorStatus, error) {
	director := v.director
	var err error
	switch command.Action {
	case "trigger":
		var scene *config.DirectorScene
		for i := range v.spec.DirectorScenes {
			if v.spec.DirectorScenes[i].ID == command.Scene {
				scene = &v.spec.DirectorScenes[i]
				break
			}
		}
		if scene == nil {
			err = ErrSceneCommand
			break
		}
		current := director.engine.Snapshot(now)
		// One instance per configured scene bounds the effective layer count
		// by the validated library, including actions hidden by arbitration.
		for _, group := range [][]automation.DirectorActivation{current.Active, current.Pending} {
			for _, entry := range group {
				if entry.SceneID == command.Scene && entry.ID != command.ID && (entry.Mode != automation.DirectorSet || command.Mode != string(automation.DirectorSet)) {
					if !strings.HasPrefix(entry.ID, appearanceScenePrefix) {
						err = ErrSceneConflict
					}
				}
			}
		}
		if err == nil {
			_, err = director.engine.Trigger(automation.DirectorAction{
				ID: command.ID, SceneID: command.Scene, Mode: automation.DirectorMode(command.Mode),
				Priority: scene.Priority, Duration: time.Duration(command.TTLSeconds) * time.Second,
				Cooldown: time.Duration(scene.CooldownMS) * time.Millisecond,
				Debounce: time.Duration(scene.DebounceMS) * time.Millisecond,
			}, now)
		}
	case "cancel":
		_, err = director.engine.Cancel(command.ID, now)
		if err == nil {
			director.cancelScheduledActivation(command.ID)
			director.cancelAlertActivation(command.ID)
		}
	case "renew":
		_, err = director.engine.Renew(command.ID, time.Duration(command.TTLSeconds)*time.Second, now)
	}
	result := "applied"
	if err != nil {
		result = "rejected"
	}
	// Retain identifiers only after the arbiter has accepted them. Arbitrary
	// rejected payloads must never become an unbounded or secret-bearing log.
	event := DirectorEvent{Time: now, Action: command.Action, Result: result}
	if err == nil {
		event.ID, event.Scene, event.Mode = command.ID, command.Scene, command.Mode
	}
	director.record(event)
	v.refreshDirector(g, in, now)
	return v.directorStatus(now), err
}

func (d *directorState) record(event DirectorEvent) {
	if len(d.events) == 32 {
		copy(d.events, d.events[1:])
		d.events = d.events[:31]
	}
	d.events = append(d.events, event)
}

// Caller holds Gateway.mu. Expiry callbacks check both the state identity
// and timer generation so a reload or renewal cannot restore obsolete layers.
func (v *variant) refreshDirector(g *Gateway, in *input, now time.Time) {
	if v.director == nil {
		return
	}
	d := v.director
	v.expireOutputMotion(now)
	if len(v.appearances) > 0 {
		v.syncAppearanceStates(g, now)
	}
	v.syncAppearanceScenes(now)
	current := d.engine.Snapshot(now)
	if d.cruise != nil {
		d.advanceCruise(now, current)
	}
	updated := v.effectiveSpec(now)
	sameWorker := v.done != nil && reflect.DeepEqual(v.applied, updated)
	if v.syncAppearancePlayback(now, sameWorker) {
		v.syncAppearanceScenes(now)
		current = d.engine.Snapshot(now)
		updated = v.effectiveSpec(now)
		sameWorker = v.done != nil && reflect.DeepEqual(v.applied, updated)
	}
	if !sameWorker && v.done != nil && v.processing.CanContinueAfterVideo(v.applied, updated, in.source.Fanout, v.output) {
		// The first protected camera picture has already been published. A
		// restart here would freeze it until the camera's next random access.
		v.applied = updated
	} else if !sameWorker {
		resetAnimation := true
		if v.done != nil && v.applied.Motion != updated.Motion {
			previous, current := v.applied, updated
			previous.Motion, current.Motion = nil, nil
			resetAnimation = !reflect.DeepEqual(previous, current)
		}
		v.restart(updated, in.source.Fanout, g.filterLimiter, resetAnimation)
	}
	v.watchActivePlayback(g, in)
	deadline := v.appearanceDeadline(now, current.NextDeadline)
	if d.motion != nil && (deadline.IsZero() || d.motion.expires.Before(deadline)) {
		deadline = d.motion.expires
	}
	if d.cruise != nil {
		if next := d.cruise.next; !next.IsZero() && (deadline.IsZero() || next.Before(deadline)) {
			deadline = next
		}
	}
	if deadline.Equal(d.deadline) {
		return
	}
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.epoch++
	d.deadline = deadline
	if d.deadline.IsZero() {
		return
	}
	epoch := d.epoch
	d.timer = time.AfterFunc(max(time.Millisecond, time.Until(d.deadline)), func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if v.director != d || d.epoch != epoch || v.ctx.Err() != nil {
			return
		}
		d.timer, d.deadline = nil, time.Time{}
		v.refreshDirector(g, in, time.Now())
	})
}

func (v *variant) directorStatus(now time.Time) DirectorStatus {
	status := DirectorStatus{Configured: len(v.spec.DirectorScenes) > 0 || len(v.appearances) > 0 || len(v.spec.OutputMotions) > 0, State: "idle"}
	if v.output.Active() {
		status.State = "waiting_keyframe"
		if pts, ok := v.output.LastPTS(); ok && (!v.hadPTS || pts != v.priorPTS) {
			status.State = "running"
		}
	}
	if v.director == nil {
		return status
	}
	current := v.director.engine.Snapshot(now)
	status.Motion = v.outputMotionStatus()
	if current.Scene != nil {
		status.Scene = current.Scene.SceneID
		status.Activation = current.Scene.ID
		status.Mode = string(current.Scene.Mode)
	}
	status.RestoreScene = current.RestoreSceneID
	if cruise := v.director.cruise; cruise != nil {
		status.Cruise = cruise.status()
		if !status.Cruise.Paused {
			status.Scene = cruise.preset()
			status.Mode = "cruise"
		} else if status.RestoreScene == "" {
			status.RestoreScene = cruise.preset()
		}
	}
	entries := func(activations []automation.DirectorActivation) []DirectorEntry {
		items := make([]DirectorEntry, 0, len(activations))
		for _, activation := range activations {
			item := DirectorEntry{ID: activation.ID, Scene: activation.SceneID, Mode: string(activation.Mode), Priority: activation.Priority}
			if !activation.ActivatedAt.IsZero() {
				item.ActivatedAt = &activation.ActivatedAt
			}
			if !activation.ExpiresAt.IsZero() {
				item.ExpiresAt = &activation.ExpiresAt
			}
			if !activation.ReadyAt.IsZero() {
				item.ReadyAt = &activation.ReadyAt
			}
			items = append(items, item)
		}
		return items
	}
	status.Active, status.Overlays, status.Pending = entries(current.Active), entries(current.Overlays), entries(current.Pending)
	if len(current.Pending) > 0 && current.Scene == nil && len(current.Overlays) == 0 {
		status.State = "pending"
	}
	if next := v.director.deadline; !next.IsZero() {
		status.NextChange = &next
	}
	status.Events = slices.Clone(v.director.events)
	if len(v.appearances) > 0 {
		status.Appearances = make([]AppearanceStatus, 0, len(v.appearances))
		worker, first := v.processing.RenderState()
		viewed := v.output.Active()
		progress := make(deliverySamples)
		for _, rule := range v.appearances {
			entry := rule.status(now, rule.outputState(worker, viewed, first))
			if rule.live != nil {
				entry.LiveDuration = rule.liveStatus(progress.get(rule.live.clock, true))
			}
			status.Appearances = append(status.Appearances, entry)
		}
		slices.SortFunc(status.Appearances, func(a, b AppearanceStatus) int { return strings.Compare(a.ID, b.ID) })
	}
	return status
}
