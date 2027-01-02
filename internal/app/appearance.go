//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"maps"
	"reflect"
	"slices"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const appearanceTolerance = 2500 * time.Millisecond
const appearanceStartupLimit = 15 * time.Second
const appearanceScenePrefix = "appearance."

// Only variants with rules own scheduling state. Gateway.mu serializes rule
// evaluation, configuration, actions and the choice of the encoded render spec.
type appearanceState struct {
	plan            *config.AppearancePlan
	live            *appearanceLiveClock
	checkpoint      *appearanceCheckpointBinding
	days            [appearanceRecordedDays]appearanceDay
	recentEvents    []AppearanceHistoryEvent
	savedHistory    *appearanceHistoryCheckpoint
	next            time.Time
	ready           time.Time
	until           time.Time
	cooldown        time.Time
	startDeadline   time.Time
	window          bool
	windowStart     time.Time
	windowEnd       time.Time
	variableExpires time.Time
	suppressed      bool
	paused          bool
	skipNext        bool
	readySkip       bool
	firstSkipped    bool
	active          bool
	rendered        bool
	epoch           uint64
	reason          string
}

func (s *appearanceState) visible() bool {
	return s == nil || s.active
}

func (s *appearanceState) status(now time.Time, output string) AppearanceStatus {
	state := "waiting"
	switch {
	case s.paused:
		state = "paused"
	case !s.ready.IsZero():
		state = "pending"
	case s.active:
		state = "active"
	case s.cooldown.After(now):
		state = "cooldown"
	case s.suppressed:
		state = "suppressed"
	case s.plan.Rule.Mode == "once" && s.next.IsZero():
		state = "finished"
	case s.plan.Rule.Mode == "live_start" && (s.epoch != 0 || s.firstSkipped):
		state = "finished"
	case s.live != nil && s.plan.LiveDuration.ThresholdSeconds(s.liveSlots()) == 0:
		state = "finished"
	}
	next := s.next
	if !s.ready.IsZero() && (next.IsZero() || s.ready.Before(next)) {
		next = s.ready
	}
	var cooldown time.Time
	if now.Before(s.cooldown) {
		cooldown = s.cooldown
	}
	windowStart, windowEnd := s.windowStart, s.windowEnd
	if s.paused {
		next, windowStart, windowEnd = time.Time{}, time.Time{}, time.Time{}
	}
	today, runs := s.runsToday(now)
	return AppearanceStatus{ID: s.plan.Rule.ID, Mode: s.plan.Rule.Mode, State: state,
		Reason: s.reason, NextAt: next, ExpiresAt: s.until, CooldownUntil: cooldown, WindowStart: windowStart, WindowEnd: windowEnd, Output: output,
		Today: today, TodayRuns: runs, History: s.historyStatus(now), SkipNext: s.skipNext, CanSkip: !s.paused && s.skipAvailable()}
}

func (s *appearanceState) outputState(worker string, viewed, first bool) string {
	if !s.active {
		return ""
	}
	if !s.rendered {
		return "gated"
	}
	if !viewed {
		return "idle"
	}
	switch worker {
	case "encoding":
		if first {
			return "running"
		}
		return "starting"
	case "waiting_keyframe", "retrying", "queued", "standby":
		return worker
	default:
		return "starting"
	}
}

func (s *appearanceState) start(now time.Time, epoch uint64) {
	s.ready = time.Time{}
	s.readySkip = false
	s.active = true
	s.epoch = epoch
	s.recordStart(now)
	s.cooldown = now.Add(time.Duration(s.plan.Rule.CooldownMS) * time.Millisecond)
	s.until, s.startDeadline = time.Time{}, time.Time{}
	if seconds := s.plan.Rule.DurationSeconds; seconds != 0 {
		s.until = now.Add(time.Duration(seconds) * time.Second)
	}
	if s.plan.Rule.Playback == "once" {
		if s.until.IsZero() {
			// Bound the entire activation, including idle and queued time.
			s.until = now.Add(appearanceStartupLimit + assets.MaxDurationSeconds*time.Second)
		}
	}
}

func (s *appearanceState) stop(reason string) bool {
	changed := s.active || !s.ready.IsZero()
	if changed {
		if s.live != nil && s.plan.LiveDuration.Repeat == "after_finish" {
			if s.live.clock != nil {
				s.live.anchor = s.live.clock.Progress(false).Total
			}
		}
		s.active = false
		s.ready, s.until, s.startDeadline = time.Time{}, time.Time{}, time.Time{}
		s.readySkip = false
		s.reason = reason
	}
	return changed
}

func (s *appearanceState) trigger(now time.Time, reason string, nextEpoch func() uint64) bool {
	if s.paused {
		return false
	}
	rule := s.plan.Rule
	if s.active {
		switch rule.Repeat {
		case "extend":
			if s.consumeSkip() {
				return false
			}
			s.until = now.Add(time.Duration(rule.DurationSeconds) * time.Second)
			s.reason = "extended"
			return true
		case "restart":
		default:
			return false
		}
	}
	if now.Before(s.cooldown) {
		s.reason = "cooldown"
		return false
	}
	if !s.ready.IsZero() {
		// A repeated event keeps the pending occurrence. A variable condition
		// must continuously hold until the original deadline.
		return false
	}
	s.reason = reason
	if rule.DebounceMS > 0 {
		s.ready = now.Add(time.Duration(rule.DebounceMS) * time.Millisecond)
		s.readySkip = s.skipNext
		return true
	}
	if reason != "live_duration" && s.consumeSkip() {
		s.firstSkipped = reason == "live_start"
		return false
	}
	s.start(now, nextEpoch())
	return true
}

// A late wake accepts a current point within one monitor interval of slack
// only. A held condition can be cancelled until it next becomes true. Missed
// slots never become an insertion backlog, even after a multi-day sleep.
func (s *appearanceState) advance(now time.Time, values map[string]AppearanceValue, nextEpoch func() uint64) {
	if s.paused {
		return
	}
	rule := s.plan.Rule
	if !s.until.IsZero() && !now.Before(s.until) {
		s.stop("duration_elapsed")
	}
	inWindow := true
	if calendar := s.plan.Calendar; calendar != nil {
		if s.windowStart.IsZero() || !now.Before(s.windowEnd) {
			start, end := calendar.Window(now)
			if !s.windowStart.Equal(start) {
				s.stop("window_ended")
				s.suppressed, s.window = false, false
			}
			s.windowStart, s.windowEnd = start, end
		}
		inWindow = !s.windowStart.IsZero() && !now.Before(s.windowStart)
	}
	if rule.Mode == "variable" {
		s.variableExpires = time.Time{}
		if inWindow {
			// Evaluation can short-circuit. Track all live dependencies so
			// the next expiry is considered even if a sibling matched first.
			for _, key := range s.plan.VariableKeys() {
				at := values[key].ExpiresAt
				if now.Before(at) && (s.variableExpires.IsZero() || at.Before(s.variableExpires)) {
					s.variableExpires = at
				}
			}
			inWindow = s.plan.MatchesVariables(func(key string) []byte {
				value := values[key]
				if !now.Before(value.ExpiresAt) {
					return nil
				}
				return value.JSON
			})
		}
	}
	if !inWindow {
		s.stop("trigger_cleared")
		s.suppressed = false
	}
	wasInWindow := s.window
	s.window = inWindow
	if !s.ready.IsZero() && !now.Before(s.ready) && !s.suppressed {
		if now.Sub(s.ready) > appearanceTolerance && rule.Mode != "variable" && rule.Mode != "calendar" {
			s.stop("missed")
		} else if s.readySkip && s.consumeSkip() {
			s.ready = time.Time{}
			s.readySkip = false
		} else {
			s.start(now, nextEpoch())
		}
	}
	switch rule.Mode {
	case "live_duration":
		s.advanceLive(now, nextEpoch)
	case "always":
		if !s.active && !s.suppressed {
			s.reason = "always"
			s.start(now, nextEpoch())
		}
	case "calendar", "variable":
		if rule.Mode == "calendar" && !s.next.IsZero() && !now.Before(s.next) {
			s.next = s.plan.Next(now)
		}
		if inWindow && !wasInWindow && !s.suppressed {
			s.trigger(now, rule.Mode, nextEpoch)
		}
	case "once", "interval", "random":
		if !s.next.IsZero() && !now.Before(s.next) {
			due := s.next
			s.next = s.plan.Next(now)
			s.suppressed = false
			if inWindow && !due.Before(s.windowStart) && now.Sub(due) <= appearanceTolerance {
				s.trigger(now, rule.Mode, nextEpoch)
			} else if !s.active {
				s.reason = "missed"
			}
		}
	}
	if rule.Mode == "once" && s.next.IsZero() && s.ready.IsZero() {
		s.skipNext = false
	}
}

func (v *variant) newAppearanceEpoch() uint64 {
	v.appearanceEpoch++
	return v.appearanceEpoch
}

func (v *variant) prepareAppearances(g *Gateway, scope appearanceCheckpointScope, spec config.Filter, rules map[string]*config.AppearanceRule) (func(time.Time), error) {
	var windows []*config.ScheduleMatcher
	var states map[string]*appearanceState
	var fresh []*appearanceState
	var retentionChanges []func()
	if len(rules) > 0 {
		for _, scene := range spec.Scenes {
			window, err := config.CompileSchedule(scene.Schedule)
			if err != nil {
				return nil, err
			}
			windows = append(windows, window)
		}
		states = make(map[string]*appearanceState, len(rules))
		for id, rule := range rules {
			state := v.appearances[id]
			if state == nil || !state.sameAppearance(rule) || v.appearanceScope != scope && (state.checkpoint != nil || needsAppearanceCheckpoint(rule)) {
				plan, err := config.CompileAppearance(*rule)
				if err != nil {
					return nil, err
				}
				state = &appearanceState{plan: plan}
				if needsAppearanceCheckpoint(rule) {
					state.checkpoint = newAppearanceCheckpointBinding(&g.appearanceCheckpoints, scope, rule)
				}
				fresh = append(fresh, state)
			} else if state.plan.Rule.PersistHistory != rule.PersistHistory {
				var binding *appearanceCheckpointBinding
				if needsAppearanceCheckpoint(rule) {
					binding = newAppearanceCheckpointBinding(&g.appearanceCheckpoints, scope, rule)
				}
				retentionChanges = append(retentionChanges, func() {
					state.plan.Rule.PersistHistory = rule.PersistHistory
					state.checkpoint = binding
					state.recentEvents, state.savedHistory = nil, nil
				})
			}
			states[id] = state
		}
	}
	return func(now time.Time) {
		for _, apply := range retentionChanges {
			apply()
		}
		for _, state := range fresh {
			state.next = state.plan.Next(now.Add(-time.Nanosecond))
			state.restoreAppearanceCheckpoint()
		}
		v.appearanceWindows, v.appearances = windows, states
		if len(states) == 0 {
			v.stopAppearanceWatch()
		}
		v.configureLiveClock()
	}, nil
}

func (s *appearanceState) sameAppearance(rule *config.AppearanceRule) bool {
	prior, next := s.plan.Rule, *rule
	prior.PersistHistory, next.PersistHistory = false, false
	return reflect.DeepEqual(prior, next)
}

type appearanceWatcher struct {
	stop context.CancelFunc
	wake chan struct{}
}

// The filter controller already consumes the fanout's subscriber change
// channel. Listen to its coalesced admission, idle and EOF edges instead of
// polling each rule or racing with the controller for those notices.
func (v *variant) watchActivePlayback(g *Gateway, in *input) {
	v.configureLiveClock()
	watching := v.director != nil && v.director.motion != nil || slices.ContainsFunc(v.applied.Layers, func(layer config.FilterLayer) bool {
		return layer.Type == "video" && !layer.Disabled && !layer.VideoLoop && layer.PlaybackEpoch != 0
	})
	for _, state := range v.appearances {
		if state.active && state.plan.Rule.Playback == "once" {
			watching = true
			break
		}
	}
	thresholds := v.liveThresholds()
	if !watching && len(thresholds) == 0 {
		v.stopAppearanceWatch()
		return
	}
	if v.appearanceWatch != nil {
		v.output.DisarmDeliveries()
		thresholds.arm(v.appearanceWatch.wake)
		return
	}
	ctx, stop := context.WithCancel(v.ctx)
	wake := make(chan struct{}, 1)
	watch := &appearanceWatcher{stop: stop, wake: wake}
	v.appearanceWatch = watch
	v.processing.WatchAppearance(wake)
	thresholds.arm(wake)
	go func() {
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				g.mu.Lock()
				if ctx.Err() == nil && v.appearanceWatch == watch {
					v.refreshDirector(g, in, time.Now())
				}
				g.mu.Unlock()
			}
		}
	}()
}

func (v *variant) stopAppearanceWatch() {
	if v.appearanceWatch != nil {
		v.output.DisarmDeliveries()
		v.appearanceWatch.stop()
		v.appearanceWatch = nil
		v.processing.WatchAppearance(nil)
	}
}

func (v *variant) appearance(rule *config.AppearanceRule) *appearanceState {
	if rule == nil {
		return nil
	}
	return v.appearances[rule.ID]
}

func (v *variant) appearanceLayers(layers []config.FilterLayer, template, scene *appearanceState, selected, onlyOwn bool) []config.FilterLayer {
	if len(v.appearances) == 0 && !slices.ContainsFunc(layers, func(layer config.FilterLayer) bool { return layer.Appearance != nil }) {
		return layers
	}
	out := make([]config.FilterLayer, 0, len(layers))
	for _, layer := range layers {
		own := v.appearance(layer.Appearance)
		if layer.AppearanceEligible() && (!template.visible() || !own.visible() || onlyOwn && own == nil) {
			continue
		}
		layer.Appearance = nil
		if layer.Disabled {
			out = append(out, layer)
			continue
		}
		for _, state := range [...]*appearanceState{template, scene, own} {
			if state == nil || !state.active || !layer.AppearanceEligible() {
				continue
			}
			layer.AppearanceEpoch = max(layer.AppearanceEpoch, state.epoch)
			if layer.Type == "video" {
				if playback := state.plan.Rule.Playback; playback != "" {
					layer.VideoLoop = playback == "loop"
					layer.PlaybackEpoch = state.epoch
				} else if layer.PlaybackEpoch == 0 && state.plan.Rule.Mode != "always" &&
					(!state.until.IsZero() || !state.windowEnd.IsZero() || !state.variableExpires.IsZero()) {
					layer.PlaybackEpoch = state.epoch
				}
			}
			if selected && (state.plan.Rule.Playback == "" || layer.Type == "video") {
				state.rendered = true
			}
		}
		out = append(out, layer)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (v *variant) syncAppearanceStates(g *Gateway, now time.Time) {
	var completed string
	checkedDelivery, started := false, false
	for id, state := range v.appearances {
		before, pending, epoch, reason := state.active, !state.ready.IsZero(), state.epoch, state.reason
		slots := state.liveSlots()
		state.advance(now, g.appearanceVariables, v.newAppearanceEpoch)
		if state.checkpoint != nil && slots != state.liveSlots() {
			state.checkpoint.storage.flushSoon = true
		}
		if state.waitingForStart() && v.director != nil && v.director.liveClock != nil {
			if !checkedDelivery {
				started = v.director.liveClock.Progress(false).Live
				checkedDelivery = true
			}
			if started {
				state.trigger(now, "live_start", v.newAppearanceEpoch)
			}
		}
		if state.active && state.plan.Rule.Playback == "once" {
			_, ended := v.processing.VideoProgress(state.epoch)
			if ended {
				state.stop("playback_ended")
				completed = id
			}
		}
		if v.director != nil && (before != state.active || pending != !state.ready.IsZero() || epoch != state.epoch || reason != state.reason) {
			v.recordAppearance(state, now, "appearance")
		}
	}
	if completed == "" {
		return
	}
	// Only the playback controller for this epoch can emit this edge. Advance
	// all previous activations first so layer order never changes the result.
	for _, state := range v.appearances {
		if state.paused || state.plan.Rule.AfterRule != completed {
			continue
		}
		state.suppressed = false
		armed := state.skipNext
		if state.trigger(now, "after_playback", v.newAppearanceEpoch) || armed && !state.skipNext {
			v.recordAppearance(state, now, "appearance")
		}
	}
}

// A finite clip waits for a viewer and encoder admission before the first
// frame deadline starts. Timing continues through retries after admission.
func (v *variant) syncAppearancePlayback(now time.Time, sameWorker bool) bool {
	if v.appearanceWatch == nil {
		return false
	}
	worker, _ := v.processing.RenderState()
	stopped := false
	for _, state := range v.appearances {
		if !state.active || state.plan.Rule.Playback != "once" {
			continue
		}
		started, _ := v.processing.VideoProgress(state.epoch)
		if started || !state.rendered || !v.output.Active() {
			state.startDeadline = time.Time{}
			continue
		}
		if state.startDeadline.IsZero() && sameWorker && (worker == "waiting_keyframe" || worker == "encoding") {
			state.startDeadline = now.Add(appearanceStartupLimit)
		}
		if !state.startDeadline.IsZero() && !now.Before(state.startDeadline) && state.stop("startup_timeout") {
			v.recordAppearance(state, now, "appearance")
			stopped = true
		}
	}
	return stopped
}

// Select a single deadline for the entire branch. Idle manual/event rules
// do not arm a timer. Encoder state and EOF arrive through the watcher.
func (v *variant) appearanceDeadline(now, deadline time.Time) time.Time {
	consider := func(at time.Time) {
		if !at.IsZero() && (deadline.IsZero() || at.Before(deadline)) {
			deadline = at
		}
	}
	for _, s := range v.appearances {
		if s.paused {
			continue
		}
		consider(s.ready)
		consider(s.until)
		consider(s.startDeadline)
		consider(s.variableExpires)
		if s.plan.Calendar != nil && (s.active || !s.ready.IsZero() || s.plan.Rule.Mode == "calendar" || s.plan.Rule.Mode == "variable") {
			if s.windowStart.After(now) {
				consider(s.windowStart)
			} else {
				consider(s.windowEnd)
			}
		}
		if s.plan.Rule.Mode != "calendar" {
			consider(s.next)
		}
	}
	for _, window := range v.appearanceWindows {
		start, end := window.Window(now)
		if start.After(now) {
			consider(start)
		} else {
			consider(end)
		}
	}
	return deadline
}

func (v *variant) syncAppearanceScenes(now time.Time) {
	if v.director == nil || len(v.spec.DirectorScenes) == 0 {
		return
	}
	d := v.director
	current := d.engine.Snapshot(now)
	for _, scene := range v.spec.DirectorScenes {
		id := appearanceScenePrefix + scene.ID
		state := v.appearance(scene.Appearance)
		wanted := state != nil && state.active
		if scene.Appearance == nil {
			wanted = slices.ContainsFunc(scene.Layers, func(layer config.FilterLayer) bool {
				own := v.appearance(layer.Appearance)
				return !layer.Disabled && own != nil && own.active
			})
		}
		// A single scene instance is enough. Explicit activations retain
		// their mode, duration, arbitration and restoration behavior.
		auto, explicit := false, false
		for _, group := range [2][]automation.DirectorActivation{current.Active, current.Pending} {
			for _, activation := range group {
				if activation.SceneID != scene.ID {
					continue
				}
				if activation.ID == id {
					auto = true
				} else {
					explicit = true
				}
			}
		}
		var err error
		if auto && (!wanted || explicit) {
			current, err = d.engine.Cancel(id, now)
		} else if !auto && wanted && !explicit {
			current, err = d.engine.Trigger(automation.DirectorAction{ID: id, SceneID: scene.ID,
				Mode: automation.DirectorFault, Priority: scene.Priority}, now)
		}
		if err != nil {
			d.record(DirectorEvent{Time: now, Action: "appearance", ID: id, Scene: scene.ID, Result: "rejected"})
		}
	}
}

// retainAppearanceBindings runs under the reload lock. A removed binding drops
// its retained value, including editors that attach after configuration loads.
func (g *Gateway) retainAppearanceBindings() {
	keys := g.cfg.AppearanceVariableKeys()
	if len(keys) == 0 {
		g.appearanceVariables = nil
		return
	}
	values := make(map[string]AppearanceValue, len(keys))
	for key := range keys {
		values[key] = g.appearanceVariables[key]
	}
	g.appearanceVariables = values
	for _, in := range g.inputs {
		if in.virtual != nil {
			in.virtual.SetProgramVariables(nil, g.lookupProgramVariable)
		}
	}
}

func (g *Gateway) lookupProgramVariable(key string) ([]byte, time.Time) {
	value := g.appearanceVariables[key]
	return value.JSON, value.ExpiresAt
}

func (g *Gateway) AppearanceVariableKeys() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Sorted(maps.Keys(g.appearanceVariables))
}

func (g *Gateway) SetAppearanceVariables(values map[string]AppearanceValue) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var changed map[string]bool
	for key := range g.appearanceVariables {
		if g.storeAppearanceValue(key, values[key]) {
			if changed == nil {
				changed = make(map[string]bool)
			}
			changed[key] = true
		}
	}
	if len(changed) > 0 {
		g.refreshDependentAppearances(func(key string) bool { return changed[key] })
	}
}

func (g *Gateway) UpdateAppearanceVariable(key string, value AppearanceValue) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.storeAppearanceValue(key, value) {
		g.refreshDependentAppearances(func(candidate string) bool { return candidate == key })
	}
}

func (g *Gateway) storeAppearanceValue(key string, value AppearanceValue) bool {
	previous, needed := g.appearanceVariables[key]
	if !needed {
		return false
	}
	if len(value.JSON) > 4096 || !time.Now().Before(value.ExpiresAt) {
		value = AppearanceValue{}
	}
	if bytes.Equal(previous.JSON, value.JSON) && previous.ExpiresAt.Equal(value.ExpiresAt) {
		return false
	}
	value.JSON = bytes.Clone(value.JSON)
	g.appearanceVariables[key] = value
	return true
}

func (g *Gateway) refreshDependentAppearances(matches func(string) bool) {
	now := time.Now()
	refresh := func(in *input, v *variant) {
		if v.ctx.Err() != nil {
			return
		}
		for _, binding := range v.spec.Enhancement.EnvironmentBindings() {
			if matches(binding.Variable) {
				g.syncEnhancementEnvironment(v, v.spec.Enhancement)
				break
			}
		}
		g.syncWidgetVariables(v, matches)
		for _, state := range v.appearances {
			if slices.ContainsFunc(state.plan.VariableKeys(), matches) {
				v.refreshDirector(g, in, now)
				return
			}
		}
	}
	for _, in := range g.inputs {
		if in.virtual != nil {
			in.virtual.SetProgramVariables(matches, g.lookupProgramVariable)
		}
		for _, v := range in.variants {
			refresh(in, v)
		}
		// Gateway.mu serializes changes to both variant maps.
		for _, v := range in.virtuals {
			refresh(in, v)
		}
	}
}

func (g *Gateway) AppearanceStatus(source, filter string) (DirectorStatus, error) {
	if g == nil || !ValidAppearanceBranch(source, filter) {
		return DirectorStatus{}, ErrSceneCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, v := g.directorVariant(source, filter)
	if v == nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	return v.directorStatus(time.Now()), nil
}

func (g *Gateway) Appearance(command AppearanceCommand) (DirectorStatus, error) {
	if g == nil || !command.ValidWorkbench() {
		return DirectorStatus{}, ErrSceneCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in, v := g.directorVariant(command.Source, command.Filter)
	if v == nil {
		return DirectorStatus{}, ErrSceneUnavailable
	}
	state := v.appearances[command.Rule]
	if state == nil {
		return DirectorStatus{}, ErrSceneCommand
	}
	now := time.Now()
	v.refreshDirector(g, in, now)
	switch command.Action {
	case "trigger":
		mode := state.plan.Rule.Mode
		if mode == "manual" && command.Event != "" || mode == "event" && command.Event != state.plan.Rule.Event || mode != "manual" && mode != "event" {
			return DirectorStatus{}, ErrSceneCommand
		}
		if state.paused {
			return v.directorStatus(now), ErrAppearancePaused
		}
		if state.plan.Calendar != nil && !state.plan.Calendar.ActiveAt(now) {
			return v.directorStatus(now), ErrAppearanceOutsideWindow
		}
		state.suppressed = false
		if !state.trigger(now, mode, v.newAppearanceEpoch) && state.reason == "cooldown" {
			return v.directorStatus(now), automation.ErrDirectorCooldown
		}
	case "cancel":
		if command.Event != "" || state.plan.Rule.Mode == "always" {
			return DirectorStatus{}, ErrSceneCommand
		}
		if !state.stop("cancelled") {
			return v.directorStatus(now), nil
		}
		state.suppressed = true
	case "pause":
		if state.paused {
			return v.directorStatus(now), nil
		}
		state.setPaused(now, true)
		state.reason = "paused"
	case "resume":
		if !state.paused {
			return v.directorStatus(now), nil
		}
		state.setPaused(now, false)
		v.configureLiveClock()
		state.reason = "resumed"
	case "skip_next":
		if state.paused {
			return v.directorStatus(now), ErrAppearancePaused
		}
		if !state.skipAvailable() {
			return v.directorStatus(now), ErrAppearanceSkipUnavailable
		}
		state.skipNext = true
		state.reason = "skip_armed"
	case "undo_skip":
		if !state.skipNext {
			return v.directorStatus(now), nil
		}
		state.skipNext = false
		state.readySkip = false
		state.reason = "skip_cleared"
	default:
		return DirectorStatus{}, ErrSceneCommand
	}
	v.recordAppearance(state, now, "appearance_"+command.Action)
	v.refreshDirector(g, in, now)
	return v.directorStatus(now), nil
}
