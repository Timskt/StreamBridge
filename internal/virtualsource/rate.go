//go:build !lite && !liteweb

package virtualsource

import (
	"errors"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

var errProgramSuperseded = errors.New("virtual program replaced before its first picture")

// All consumers of a shared channel use the same history. Allocation is
// deferred until a limited item emits a picture, then bounded by its quota.
// The transport mutex guards both the history and the admitted occurrence.
type programRate struct {
	history [32]startHistory
	current programOccurrence
}

type programOccurrence struct {
	slot  time.Duration
	index int // one-based; zero means no admitted slot
	epoch uint64
}

type startHistory struct {
	starts []time.Time
	next   int
}

func (h *startHistory) record(limit config.VirtualRateLimit, now time.Time) {
	if h.starts == nil {
		h.starts = make([]time.Time, limit.Starts)
	}
	h.starts[h.next] = now
	h.next = (h.next + 1) % limit.Starts
}

func (h startHistory) blockedUntil(limit config.VirtualRateLimit, now time.Time) time.Time {
	if h.starts == nil || h.starts[h.next].IsZero() {
		return time.Time{}
	}
	release := h.starts[h.next].Add(time.Duration(limit.WindowSeconds) * time.Second)
	if !now.Before(release) {
		return time.Time{}
	}
	return release
}

func (h startHistory) used(limit config.VirtualRateLimit, now time.Time) int {
	earliest := now.Add(-time.Duration(limit.WindowSeconds) * time.Second)
	var used int
	for _, start := range h.starts {
		if start.After(earliest) {
			used++
		}
	}
	return used
}

func (s *Source) programAvailability(p program, now time.Time, occurrence programOccurrence) availability {
	if !p.limited {
		return p.availability(now, nil, occurrence)
	}
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	return p.availability(now, s.control.rate, occurrence)
}

// Commit a complete, paced first picture before publishing it. A command
// observed before this point supersedes playback without consuming a start.
// A command observed afterwards must see the new quota, even if a subscriber
// reacts immediately to the first AU. Never hold the mutex while publishing.
func (s *Source) recordProgramStart(part *encodingPart, now time.Time) error {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	if s.control.desired.revision != part.revision {
		return errProgramSuperseded
	}
	limit := part.item.RateLimit
	rate := s.control.rate
	if part.insert != nil {
		rate.history[part.insert.item.index].record(*limit, now)
	} else if part.occurrence.index != 0 && rate.current != part.occurrence {
		rate.history[part.occurrence.index-1].record(*limit, now)
		rate.current = part.occurrence
	}
	return nil
}

func (s *Source) finishOccurrence(occurrence programOccurrence) {
	if s.control.rate != nil {
		s.control.mu.Lock()
		if s.control.rate.current == occurrence {
			s.control.rate.current = programOccurrence{}
		}
		s.control.mu.Unlock()
	}
}

func (r *programRate) wait(item programItem, now time.Time) time.Time {
	if item.item.RateLimit == nil || r == nil {
		return time.Time{}
	}
	return r.history[item.index].blockedUntil(*item.item.RateLimit, now)
}

func (r *programRate) describe(result *status.VirtualProgram, p program, now time.Time) {
	if r == nil {
		return
	}
	for _, item := range p.items {
		limit := item.item.RateLimit
		if limit == nil {
			continue
		}
		row := status.VirtualProgramRate{ItemIndex: item.index + 1, Starts: r.history[item.index].used(*limit, now), Limit: limit.Starts}
		if next := r.wait(item, now); !next.IsZero() {
			row.NextAvailableAt = next.Format(time.RFC3339Nano)
		}
		result.RateLimits = append(result.RateLimits, row)
	}
}
