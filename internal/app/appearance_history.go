//go:build !lite && !liteweb

package app

import (
	"slices"
	"time"

	"streambridge/internal/config"
)

const (
	appearanceEventLimit = 10
	appearanceEventTTL   = appearanceRecordedDays * 24 * time.Hour
)

type appearanceHistoryCheckpoint struct {
	Days   []appearanceDay          `json:"days"`
	Events []AppearanceHistoryEvent `json:"events"`
}

func needsAppearanceCheckpoint(rule *config.AppearanceRule) bool {
	return rule.PersistHistory || rule.LiveDuration != nil && rule.LiveDuration.Restart == "resume"
}

// Record only scheduler outcomes. The branch's general event stream also
// contains action identifiers supplied by clients, which must stay in memory.
func (v *variant) recordAppearance(s *appearanceState, now time.Time, action string) {
	rule := &s.plan.Rule
	v.director.record(DirectorEvent{Time: now, Action: action, ID: rule.ID, Mode: rule.Mode, Result: s.reason})
	if !rule.PersistHistory {
		return
	}
	event := AppearanceHistoryEvent{Time: now.UTC(), Action: action, Result: s.reason}
	if !validAppearanceEvent(event) {
		return
	}
	if len(s.recentEvents) == appearanceEventLimit {
		copy(s.recentEvents, s.recentEvents[1:])
		s.recentEvents = s.recentEvents[:appearanceEventLimit-1]
	}
	s.recentEvents = append(s.recentEvents, event)
	s.savedHistory = nil
}

func validAppearanceEvent(event AppearanceHistoryEvent) bool {
	if event.Time.Year() < 1970 || event.Time.Year() > 9999 {
		return false
	}
	switch event.Action {
	case "appearance", "appearance_trigger", "appearance_cancel", "appearance_pause", "appearance_resume", "appearance_skip_next", "appearance_undo_skip":
	default:
		return false
	}
	switch event.Result {
	case "", "manual", "event", "once", "interval", "random", "calendar", "variable", "live_duration", "live_start", "after_playback",
		"cancelled", "extended", "window_ended", "trigger_cleared", "missed", "duration_elapsed", "playback_ended", "startup_timeout",
		"cooldown", "paused", "resumed", "skip_armed", "skip_cleared", "skipped":
		return true
	}
	return false
}

func (h *appearanceHistoryCheckpoint) valid() bool {
	if h == nil {
		return true
	}
	if len(h.Days) != appearanceRecordedDays || len(h.Events) > appearanceEventLimit {
		return false
	}
	for _, event := range h.Events {
		if !validAppearanceEvent(event) {
			return false
		}
	}
	for index, day := range h.Days {
		if day == (appearanceDay{}) {
			continue
		}
		if day.Runs == 0 || day.Day < 0 || time.Unix(int64(day.Day)*86400, 0).UTC().Year() > 9999 || int(appearanceDaySlot(day.Day)) != index {
			return false
		}
	}
	return true
}

func (s *appearanceState) trimAppearanceHistory(now time.Time) {
	cutoff := now.Add(-appearanceEventTTL)
	previous := len(s.recentEvents)
	s.recentEvents = slices.DeleteFunc(s.recentEvents, func(event AppearanceHistoryEvent) bool {
		return event.Time.Before(cutoff)
	})
	if previous != len(s.recentEvents) {
		s.savedHistory = nil
	}
	today := int32(s.date(now).Unix() / 86400)
	for index, day := range s.days {
		if day.Runs != 0 && day.Day <= today-appearanceRecordedDays {
			s.days[index] = appearanceDay{}
			s.savedHistory = nil
		}
	}
}

func (s *appearanceState) historyStatus(now time.Time) *AppearanceHistoryStatus {
	if s.checkpoint == nil || !s.plan.Rule.PersistHistory {
		return nil
	}
	s.trimAppearanceHistory(now)
	return &AppearanceHistoryStatus{Checkpoint: s.checkpoint.storage.status(), Events: slices.Clone(s.recentEvents)}
}

// Reuse immutable snapshots until a counter or event actually changes. In
// particular, sampling the live clock never copies ten events per idle rule.
func (s *appearanceState) captureHistory(now time.Time) *appearanceHistoryCheckpoint {
	if !s.plan.Rule.PersistHistory {
		return nil
	}
	s.trimAppearanceHistory(now)
	if len(s.recentEvents) == 0 && s.days == ([appearanceRecordedDays]appearanceDay{}) {
		return nil
	}
	if s.savedHistory == nil {
		s.savedHistory = &appearanceHistoryCheckpoint{Days: slices.Clone(s.days[:]), Events: slices.Clone(s.recentEvents)}
	}
	return s.savedHistory
}
