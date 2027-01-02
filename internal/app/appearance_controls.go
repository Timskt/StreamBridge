//go:build !lite && !liteweb

package app

import (
	"time"

	"streambridge/internal/media"
)

// Counts belong to a rule instance and follow the calendar's civil day
// when the rule has one. Seven fixed buckets cap memory and accommodate
// short wall-clock corrections without losing that day's count.
const appearanceRecordedDays = 7

type appearanceDay struct {
	Day  int32  `json:"day"`
	Runs uint32 `json:"runs"`
}

func (s *appearanceState) date(now time.Time) time.Time {
	year, month, day := now.Date()
	if s.plan.Calendar != nil {
		year, month, day = s.plan.Calendar.LocalDate(now)
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func (s *appearanceState) recordStart(now time.Time) {
	if s.plan.Rule.Mode == "always" {
		return // A standing rule has no scheduled activations.
	}
	date := s.date(now)
	day := int32(date.Unix() / 86400)
	entry := &s.days[appearanceDaySlot(day)]
	if entry.Day != day {
		*entry = appearanceDay{Day: day}
	}
	if entry.Runs < ^uint32(0) {
		entry.Runs++
		s.savedHistory = nil
	}
}

func appearanceDaySlot(day int32) int32 {
	return (day%appearanceRecordedDays + appearanceRecordedDays) % appearanceRecordedDays
}

func (s *appearanceState) runsToday(now time.Time) (string, uint32) {
	date := s.date(now)
	day := int32(date.Unix() / 86400)
	entry := s.days[appearanceDaySlot(day)]
	if entry.Day == day {
		return date.Format(time.DateOnly), entry.Runs
	}
	return date.Format(time.DateOnly), 0
}

func (s *appearanceState) skipAvailable() bool {
	switch s.plan.Rule.Mode {
	case "once", "interval", "random", "calendar":
		return !s.next.IsZero()
	case "live_start":
		return s.epoch == 0 && !s.firstSkipped && !s.suppressed
	case "live_duration":
		return s.plan.LiveDuration.ThresholdSeconds(s.liveSlots()) > 0
	case "variable", "event", "after_playback":
		return true
	default:
		return false
	}
}

func (s *appearanceState) setPaused(now time.Time, paused bool) {
	if s.paused == paused {
		return
	}
	if paused && s.live != nil && s.live.clock != nil {
		s.live.frozen = s.elapsedLive(s.live.clock.Progress(false))
		if s.plan.LiveDuration.Continuity == "continuous" {
			s.live.frozen = 0
		}
	}
	if paused {
		// Stop a scheduled clip or pending transition and let the director
		// restore the underlying composition. Never pause the source itself.
		s.stop("paused")
	} else {
		s.suppressed, s.window = false, false
		s.windowStart, s.windowEnd, s.variableExpires = time.Time{}, time.Time{}, time.Time{}
		s.next = s.plan.Next(now)
	}
	s.paused = paused
}

func (s *appearanceState) consumeSkip() bool {
	if !s.skipNext {
		return false
	}
	s.skipNext = false
	s.reason = "skipped"
	return true
}

func (s *appearanceState) liveSlots() int {
	if s.live == nil {
		return 0
	}
	return s.live.runs + s.live.skipped
}

func (s *appearanceState) skipLive(p media.DeliveryProgress) bool {
	if !s.consumeSkip() {
		return false
	}
	s.live.anchor = p.Total
	s.live.skipped++
	return true
}
