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
	"streambridge/internal/status"
)

var (
	ErrSceneCommand     = errors.New("invalid scene director command")
	ErrSceneUnavailable = errors.New("scene director rendition is unavailable")
	ErrSceneConflict    = errors.New("scene is already active under a different activation")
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
	Result string    `json:"result"`
}

type DirectorStatus struct {
	Cruise       *DigitalCruiseStatus `json:"cruise,omitempty"`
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
}

// Protected by Gateway.mu. The arbiter itself owns no workers. A rendition
// needs at most one timer for its next debounce, expiry or cooldown deadline.
type directorState struct {
	engine        *automation.Director
	cruise        *digitalCruiseState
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

func (v *variant) reconfigureDirector(spec config.Filter) error {
	if v.director == nil {
		return nil
	}
	policies := make([]automation.DirectorPolicy, 0, len(spec.DirectorScenes))
	for _, scene := range spec.DirectorScenes {
		policies = append(policies, automation.DirectorPolicy{SceneID: scene.ID, Priority: scene.Priority,
			Cooldown: time.Duration(scene.CooldownMS) * time.Millisecond,
			Debounce: time.Duration(scene.DebounceMS) * time.Millisecond})
	}
	now := time.Now()
	_, err := v.director.engine.Reconfigure(policies, now)
	if err == nil {
		valid := make(map[string]bool, len(spec.DirectorScenes))
		for _, scene := range spec.DirectorScenes {
			valid[scene.ID] = len(scene.TriggerAlerts) > 0
		}
		for sceneID := range v.director.alertWanted {
			if !valid[sceneID] {
				_, _ = v.director.engine.Cancel("fault-"+sceneID, now)
				delete(v.director.alertWanted, sceneID)
				delete(v.director.alertStopped, sceneID)
				delete(v.director.alertRetryAt, sceneID)
				delete(v.director.alertRejected, sceneID)
				delete(v.director.alertRetries, sceneID)
			}
		}
	}
	return err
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
					engine, err := automation.NewDirector(automation.DirectorLimits{MaxActions: 32, MaxOverlays: 8})
					if err != nil {
						continue
					}
					variant.director = &directorState{engine: engine}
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
	v.director = nil
}

func (v *variant) effectiveSpec(now time.Time) config.Filter {
	spec := v.spec
	if v.detections != nil {
		spec = withDetections(spec, v.detections.boxes)
	}
	spec.DirectorScenes = nil
	if v.director == nil {
		return spec
	}
	current := v.director.engine.Snapshot(now)
	appendScene := func(id string, primary bool) {
		for _, scene := range v.spec.DirectorScenes {
			if scene.ID == id {
				spec.Layers = append(slices.Clip(spec.Layers), scene.Layers...)
				if primary || spec.DirectorAudio == "" {
					spec.DirectorAudio = scene.Audio
					if scene.Audio == "camera" || scene.Audio == "mute" {
						spec.Mute = scene.Audio == "mute"
					}
				}
				return
			}
		}
	}
	if current.Scene != nil {
		appendScene(current.Scene.SceneID, true)
	} else if cruise := v.director.cruise; cruise != nil && !cruise.suppressed(current) {
		appendScene(cruise.preset(), true)
	}
	for _, overlay := range current.Overlays {
		appendScene(overlay.SceneID, false)
	}
	return spec
}

// DirectScene operates on one source/template branch shared by its outputs.
// It retains the output fanout, SIP dialogs and RTSP routes during a change.
func (g *Gateway) DirectScene(command DirectorCommand) (DirectorStatus, error) {
	if Lite || g == nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	if command.Source == "" || command.Filter == "" || command.TTLSeconds < 0 || command.TTLSeconds > 3600 {
		return DirectorStatus{}, ErrSceneCommand
	}
	switch command.Action {
	case "status":
		if command.ID != "" || command.Scene != "" || command.Mode != "" || command.TTLSeconds != 0 {
			return DirectorStatus{}, ErrSceneCommand
		}
	case "trigger":
		if command.ID == "" || command.Scene == "" {
			return DirectorStatus{}, ErrSceneCommand
		}
	case "cancel":
		if command.ID == "" || command.Scene != "" || command.Mode != "" || command.TTLSeconds != 0 {
			return DirectorStatus{}, ErrSceneCommand
		}
	case "renew":
		if command.ID == "" || command.Scene != "" || command.Mode != "" || command.TTLSeconds == 0 {
			return DirectorStatus{}, ErrSceneCommand
		}
	default:
		return DirectorStatus{}, ErrSceneCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	sourceID, virtualID, isVirtual := strings.Cut(command.Source, "#")
	in := g.inputs[sourceID]
	if in == nil || in.ctx.Err() != nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	var v *variant
	if isVirtual {
		in.virtualMu.RLock()
		v = in.virtuals[virtualID]
		in.virtualMu.RUnlock()
	} else {
		v = in.variants[command.Filter]
	}
	if v == nil || v.ctx.Err() != nil || v.spec.ID != command.Filter {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	now := time.Now()
	if command.Action == "status" {
		v.refreshDirector(g, in, now)
		return v.directorStatus(now), nil
	}
	if v.director == nil {
		engine, err := automation.NewDirector(automation.DirectorLimits{MaxActions: 32, MaxOverlays: 8})
		if err != nil {
			return DirectorStatus{}, err
		}
		v.director = &directorState{engine: engine}
	}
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
					err = ErrSceneConflict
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
	current := d.engine.Snapshot(now)
	deadline := current.NextDeadline
	if d.cruise != nil {
		d.advanceCruise(now, current)
		if next := d.cruise.next; !next.IsZero() && (deadline.IsZero() || next.Before(deadline)) {
			deadline = next
		}
	}
	updated := v.effectiveSpec(now)
	if !reflect.DeepEqual(v.applied, updated) {
		v.restart(updated, in.source.Fanout, g.filterLimiter, true)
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
		d.record(DirectorEvent{Time: time.Now(), Action: "advance", Result: "applied"})
		v.refreshDirector(g, in, time.Now())
	})
}

func (v *variant) directorStatus(now time.Time) DirectorStatus {
	status := DirectorStatus{Configured: len(v.spec.DirectorScenes) > 0, State: "idle"}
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
	return status
}
