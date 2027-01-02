package editor

import (
	"slices"
	"time"

	"streambridge/internal/config"
)

const maxAppearanceComparisonPoints = 24

// Points are explicit samples, never reconstructed from current gateway state.
// Events are ordered, with authored order breaking ties at the same instant.
type appearanceComparisonPoint struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Rule   string    `json:"rule,omitempty"`
	Fault  string    `json:"fault,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

type comparisonRuleHistory struct {
	activeAt    time.Time
	endedAt     time.Time
	endedReason string
	eofAt       time.Time
	signalAt    time.Time
	paused      bool
	skipNext    bool
	skippedAt   time.Time
}

type comparisonFault struct {
	reason   string
	since    time.Time
	ready    time.Time
	cooldown time.Time
}

type comparisonHistory struct {
	rules   map[string]comparisonRuleHistory
	faults  map[string]comparisonFault // keyed by scene ID
	applied int
}

func (sample appearanceComparison) compileHistory(plans map[string]*config.AppearancePlan, at time.Time) (comparisonHistory, error) {
	var history comparisonHistory
	if len(sample.History) == 0 {
		return history, nil
	}
	if len(sample.History) > maxAppearanceComparisonPoints {
		return history, errAppearanceComparison
	}
	history.rules = make(map[string]comparisonRuleHistory)
	history.faults = make(map[string]comparisonFault)
	alerts := make(map[string]bool)
	for _, scene := range sample.Filter.DirectorScenes {
		for _, alert := range scene.TriggerAlerts {
			alerts[alert] = true
		}
	}
	faults := make(map[string]time.Time, len(alerts))
	var previous time.Time
	for _, point := range sample.History {
		point.At = point.At.UTC()
		if point.At.Year() < 1970 || point.At.Year() > 9997 || point.At.Before(previous) || !point.valid(plans, alerts) {
			return comparisonHistory{}, errAppearanceComparison
		}
		previous = point.At
		if point.At.After(at) {
			continue
		}
		history.applied++
		switch point.Kind {
		case "fault_on", "fault_off":
			if point.Kind == "fault_off" {
				delete(faults, point.Fault)
			} else if faults[point.Fault].IsZero() {
				faults[point.Fault] = point.At
			}
			for _, scene := range sample.Filter.DirectorScenes {
				if !slices.Contains(scene.TriggerAlerts, point.Fault) {
					continue
				}
				state := history.faults[scene.ID]
				state.update(scene, faults, point.At)
				history.faults[scene.ID] = state
			}
		default:
			state := history.rules[point.Rule]
			state.apply(point)
			history.rules[point.Rule] = state
		}
	}
	return history, nil
}

func (point appearanceComparisonPoint) valid(plans map[string]*config.AppearancePlan, alerts map[string]bool) bool {
	switch point.Kind {
	case "fault_on", "fault_off":
		return point.Rule == "" && point.Reason == "" && alerts[point.Fault]
	}
	plan := plans[point.Rule]
	if plan == nil || point.Fault != "" {
		return false
	}
	if point.Kind == "end" {
		switch point.Reason {
		case "playback_ended", "startup_timeout":
			return plan.Rule.Playback == "once"
		case "cancelled", "duration_elapsed", "trigger_cleared", "window_ended":
			return plan.Rule.Mode != "always"
		default:
			return false
		}
	}
	if point.Reason != "" {
		return false
	}
	switch point.Kind {
	case "activated":
		return plan.Rule.Mode != "always"
	case "paused", "resumed":
		return true
	case "skip_armed", "skip_cleared", "skipped":
		return plan.Rule.Mode != "always" && plan.Rule.Mode != "manual"
	case "signal":
		return plan.Rule.Mode == "manual" || plan.Rule.Mode == "event"
	default:
		return false
	}
}

func (state *comparisonRuleHistory) apply(point appearanceComparisonPoint) {
	switch point.Kind {
	case "activated":
		state.activeAt = point.At
		state.endedAt, state.endedReason = time.Time{}, ""
		state.paused, state.skipNext = false, false
	case "end":
		state.endedAt, state.endedReason = point.At, point.Reason
		if point.Reason == "playback_ended" {
			state.eofAt = point.At
		}
	case "paused":
		state.paused = true
		state.signalAt = time.Time{}
		state.endedAt, state.endedReason = point.At, "paused"
	case "resumed":
		state.paused = false
		state.endedAt, state.endedReason = point.At, "resumed"
	case "skip_armed":
		state.skipNext = true
	case "skip_cleared":
		state.skipNext = false
	case "skipped":
		state.skipNext = false
		state.skippedAt = point.At
	case "signal":
		if !state.paused {
			state.signalAt = point.At
		}
	}
}

func (history comparisonHistory) endedPlayback(rule, sample string, at time.Time) bool {
	if rule == "" {
		return false
	}
	state := history.rules[rule]
	return sample == rule || state.eofAt.Equal(at)
}

func (state *comparisonFault) update(scene config.DirectorScene, faults map[string]time.Time, at time.Time) {
	var reason string
	for _, alert := range scene.TriggerAlerts {
		if !faults[alert].IsZero() {
			reason = alert
			break
		}
	}
	switch {
	case reason == "":
		if !state.ready.IsZero() && !at.Before(state.ready) {
			state.cooldown = state.ready.Add(time.Duration(scene.CooldownMS) * time.Millisecond)
		}
		*state = comparisonFault{cooldown: state.cooldown}
	case state.reason == "":
		state.since = at
		start := at
		if state.cooldown.After(start) {
			start = state.cooldown
		}
		state.ready = start.Add(time.Duration(scene.DebounceMS) * time.Millisecond)
	}
	state.reason = reason
}

func (state comparisonRuleHistory) evaluate(plan *config.AppearancePlan, at time.Time, result comparedAppearance) comparedAppearance {
	rule := plan.Rule
	var active bool
	if !state.activeAt.IsZero() {
		if cooldown := state.activeAt.Add(time.Duration(rule.CooldownMS) * time.Millisecond); at.Before(cooldown) {
			result.Cooldown = cooldown
		}
		active = state.endedAt.IsZero()
		if active && rule.DurationSeconds > 0 {
			result.Until = state.activeAt.Add(time.Duration(rule.DurationSeconds) * time.Second)
			active = at.Before(result.Until)
			if !active {
				result.Reason = "duration_elapsed"
			}
		}
		if active && plan.Calendar != nil {
			start, end := plan.Calendar.Window(state.activeAt)
			active = !start.IsZero() && !start.After(state.activeAt) && at.Before(end)
			if !active {
				result.Reason = "window_ended"
			}
		}
		if active && rule.Mode == "variable" && !result.Matched {
			active = false
			result.Reason = "trigger_cleared"
		}
	}
	if active {
		repeated := result.Matched && at.After(state.activeAt) && rule.Mode != "variable" && rule.Mode != "calendar"
		result.ActiveAt, result.Matched, result.State, result.Reason = state.activeAt, true, "candidate", "sampled_activation"
		if repeated {
			switch rule.Repeat {
			case "extend":
				if !state.skipNext && !state.skippedAt.Equal(at) {
					result.Until, result.Reason = at.Add(time.Duration(rule.DurationSeconds)*time.Second), "extended"
				}
			case "restart":
				switch {
				case at.Before(result.Cooldown):
					result.Reason = "cooldown"
				case rule.DebounceMS > 0:
					result.Reason = "debounce"
				case !state.skipNext && !state.skippedAt.Equal(at):
					result.ActiveAt, result.Reason = at, "sampled_restart"
					if rule.CooldownMS > 0 {
						result.Cooldown = at.Add(time.Duration(rule.CooldownMS) * time.Millisecond)
					}
					result.Until = time.Time{}
					if rule.DurationSeconds > 0 {
						result.Until = at.Add(time.Duration(rule.DurationSeconds) * time.Second)
					}
				}
			}
		}
		return result
	}
	switch {
	case state.endedAt.Equal(at) && state.endedReason != "resumed":
		result.State, result.Reason = "sample_ended", state.endedReason
	case result.Matched && at.Before(result.Cooldown):
		result.State, result.Reason = "cooldown", "cooldown"
	case result.Matched && (rule.Mode == "variable" || rule.Mode == "calendar") && result.Reason == "duration_elapsed":
		result.State, result.Matched = "sample_ended", false
	case result.Matched && rule.Mode == "variable" && state.endedReason == "cancelled":
		result.State, result.Matched, result.Reason = "sample_ended", false, "cancelled"
	case result.State == "candidate" && (state.skipNext || state.skippedAt.Equal(at)):
		result.State, result.Reason = "skipped", "skip_armed"
	case !result.Matched && result.Reason != "":
		result.State = "sample_ended"
	}
	if result.Matched && result.State != "sample_ended" {
		// A new trigger is a candidate only. Its prior activation's deadline
		// cannot be carried forward as the deadline of a new activity.
		result.Until = time.Time{}
		if result.State == "candidate" || result.State == "debounce" {
			result.Reason = ""
		}
	}
	return result
}
