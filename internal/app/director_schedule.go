//go:build !lite && !liteweb

package app

import (
	"slices"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

// The monitor owns schedule checks under Gateway.mu. Parsed timezones and
// matchers remain cached until their configuration changes. The occurrence
// latch prevents a sample from postponing debounce or undoing a manual cancel.
type directorScheduleState struct {
	spec       config.Schedule
	matcher    *config.ScheduleMatcher
	location   *time.Location
	endMinute  int
	wanted     bool
	occurrence time.Time
	retryAt    time.Time
	retries    int
	lastResult string
	suppressed bool
}

// Caller holds Gateway.mu. All scenes use the same observation time so the
// arbiter resolves simultaneous activations by priority and stable action ID.
func (g *Gateway) syncScheduledScenes(now time.Time) {
	for _, in := range g.inputs {
		if in.ctx.Err() != nil {
			continue
		}
		for _, v := range in.variants {
			if v.ctx.Err() != nil {
				continue
			}
			changed := false
			for _, scene := range v.spec.DirectorScenes {
				if scene.TriggerSchedule != nil {
					changed = v.syncScheduledScene(scene, now) || changed
				}
			}
			if v.director == nil {
				continue
			}
			for sceneID, state := range v.director.schedules {
				configured := false
				for _, scene := range v.spec.DirectorScenes {
					if scene.ID == sceneID && scene.TriggerSchedule != nil {
						configured = true
						break
					}
				}
				if !configured {
					if state.wanted {
						changed = v.director.clearScheduledScene(sceneID, now) || changed
					}
					delete(v.director.schedules, sceneID)
				}
			}
			if len(v.director.schedules) == 0 {
				v.director.schedules = nil
			}
			if changed {
				v.refreshDirector(g, in, now)
			}
		}
	}
}

func (v *variant) syncScheduledScene(scene config.DirectorScene, now time.Time) bool {
	if v.director == nil {
		engine, err := automation.NewDirector(automation.DirectorLimits{MaxActions: 32, MaxOverlays: 8})
		if err != nil {
			return false
		}
		v.director = &directorState{engine: engine}
	}
	d := v.director
	changed := false
	if d.schedules == nil {
		d.schedules = make(map[string]*directorScheduleState)
	}
	state := d.schedules[scene.ID]
	spec := scene.TriggerSchedule
	if state == nil || state.spec.TimeZone != spec.TimeZone || state.spec.Start != spec.Start || state.spec.End != spec.End ||
		!slices.Equal(state.spec.Days, spec.Days) || !slices.Equal(state.spec.IncludeDates, spec.IncludeDates) || !slices.Equal(state.spec.ExcludeDates, spec.ExcludeDates) {
		updated := &directorScheduleState{spec: *spec}
		updated.spec.Days = slices.Clone(spec.Days)
		updated.spec.IncludeDates = slices.Clone(spec.IncludeDates)
		updated.spec.ExcludeDates = slices.Clone(spec.ExcludeDates)
		updated.matcher, _ = config.CompileSchedule(*spec)
		if updated.matcher != nil {
			updated.location, _ = time.LoadLocation(spec.TimeZone)
			end, _ := time.Parse("15:04", spec.End)
			updated.endMinute = end.Hour()*60 + end.Minute()
		}
		if state != nil {
			if state.wanted {
				d.clearScheduledScene(scene.ID, now)
			}
			changed = true
		}
		state = updated
		d.schedules[scene.ID] = state
	}
	occurrence := state.activeOccurrence(now)
	if state.wanted && !occurrence.Equal(state.occurrence) {
		changed = d.clearScheduledScene(scene.ID, now)
		state.wanted = false
		state.retryAt, state.retries, state.lastResult, state.suppressed = time.Time{}, 0, "", false
	}
	if occurrence.IsZero() || state.suppressed {
		return changed
	}
	if state.wanted {
		if state.retryAt.IsZero() || now.Before(state.retryAt) {
			return changed
		}
	} else {
		state.wanted, state.occurrence = true, occurrence
	}
	state.retryAt = time.Time{}
	id := "schedule-" + scene.ID
	current := d.engine.Snapshot(now)
	var err error
	for _, group := range [][]automation.DirectorActivation{current.Active, current.Pending} {
		for _, activation := range group {
			if activation.SceneID == scene.ID && activation.ID != id {
				err = ErrSceneConflict
			}
		}
	}
	if err == nil {
		current, err = d.engine.Trigger(automation.DirectorAction{
			ID: id, SceneID: scene.ID, Mode: automation.DirectorFault, Priority: scene.Priority,
			Cooldown: time.Duration(scene.CooldownMS) * time.Millisecond,
			Debounce: time.Duration(scene.DebounceMS) * time.Millisecond,
		}, now)
	}
	result := "applied"
	if err != nil {
		result = "rejected"
	}
	if err == automation.ErrDirectorCooldown {
		state.retryAt = current.NextDeadline
	} else if err == ErrSceneConflict && state.retries < 3 {
		state.retries++
		state.retryAt = now.Add(time.Second)
	}
	if state.lastResult != result {
		d.record(DirectorEvent{Time: now, Action: "schedule_trigger", ID: id, Scene: scene.ID, Mode: "fault", Result: result})
	}
	state.lastResult = result
	return err == nil || changed
}

// An explicit cancellation also suppresses a cooldown retry for this window.
// The next interval has a new occurrence and can activate normally.
func (d *directorState) cancelScheduledActivation(id string) {
	for sceneID, state := range d.schedules {
		if state.wanted && id == "schedule-"+sceneID {
			state.retryAt, state.suppressed = time.Time{}, true
			return
		}
	}
}

func (s *directorScheduleState) activeOccurrence(now time.Time) time.Time {
	if s.matcher == nil || s.location == nil || !s.matcher.ActiveAt(now) {
		return time.Time{}
	}
	local := now.In(s.location)
	year, month, day := local.Date()
	if s.spec.Start > s.spec.End && local.Hour()*60+local.Minute() < s.endMinute {
		day--
	}
	// UTC midnight is a comparable civil-date key, independent of DST offsets.
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func (d *directorState) clearScheduledScene(sceneID string, now time.Time) bool {
	id := "schedule-" + sceneID
	current := d.engine.Snapshot(now)
	present := false
	for _, group := range [][]automation.DirectorActivation{current.Active, current.Pending} {
		for _, activation := range group {
			if activation.ID == id && activation.SceneID == sceneID && activation.Mode == automation.DirectorFault {
				present = true
			}
		}
	}
	if present {
		_, _ = d.engine.Cancel(id, now)
	}
	d.record(DirectorEvent{Time: now, Action: "schedule_clear", ID: id, Scene: sceneID, Mode: "fault", Result: "applied"})
	return present
}
