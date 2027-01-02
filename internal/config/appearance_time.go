package config

import (
	"hash/fnv"
	"time"
)

// LocalDate lends the compiled calendar's timezone to daily counters.
func (m *ScheduleMatcher) LocalDate(at time.Time) (int, time.Month, int) {
	return at.In(m.location).Date()
}

// Window returns the current or next allowed interval, [start,end). An
// overnight interval follows the civil date on which it starts. Calendar
// exceptions are bounded, so even an all-excluded week cannot loop forever.
func (m *ScheduleMatcher) Window(at time.Time) (time.Time, time.Time) {
	// Treat the service date as a civil date. Some timezones have skipped
	// entire dates, so constructing midnight or noon there can change it.
	date := civilDate(at.In(m.location))
	var first, end time.Time
	if m.days == 0 {
		for serviceDate := range m.includeDates {
			if !first.IsZero() && !m.earliestStart(serviceDate).Before(first) {
				continue
			}
			a, b := m.bounds(serviceDate, at)
			if !a.IsZero() && (first.IsZero() || a.Before(first)) {
				first, end = a, b
			}
		}
		return first, end
	}
	// With a recurring weekday, a viable window must occur by the next
	// selected weekday after the last consecutive calendar exception.
	// A wall clock can cross midnight in either direction. Around a zone
	// change, service dates need not follow UTC order. Search adjacent
	// dates and stop when even the largest IANA UTC offset cannot beat the
	// best start. Two prior dates cover a date-line shift plus overnight.
	for offset := -2; offset < (len(m.excludeDates)+3)*7; offset++ {
		serviceDate := date.AddDate(0, 0, offset)
		if !first.IsZero() && !m.earliestStart(serviceDate).Before(first) {
			break
		}
		if m.includesDate(serviceDate) {
			a, b := m.bounds(serviceDate, at)
			if !a.IsZero() && (first.IsZero() || a.Before(first)) {
				first, end = a, b
			}
		}
	}
	return first, end
}

const maxZoneOffset = 26 * time.Hour

func (m *ScheduleMatcher) earliestStart(date time.Time) time.Time {
	return date.Add(time.Duration(m.start)*time.Minute - maxZoneOffset)
}

func (m *ScheduleMatcher) bounds(date, after time.Time) (time.Time, time.Time) {
	wallStart := date.Add(time.Duration(m.start) * time.Minute)
	wallEnd := date.Add(time.Duration(m.end) * time.Minute)
	if m.start > m.end {
		wallEnd = wallEnd.Add(24 * time.Hour)
	}
	// Intersect the desired wall times with each constant-offset zone
	// segment. Gaps contribute no time. In a repeated hour, disjoint
	// segments each form a window; adjacent segments form one window.
	var start, end time.Time
	limit := wallEnd.Add(maxZoneOffset)
	if !after.Before(limit) {
		return start, end
	}
	for at := wallStart.Add(-maxZoneOffset); at.Before(limit); {
		local := at.In(m.location)
		_, offset := local.Zone()
		_, change := local.ZoneBounds()
		if !change.IsZero() && !change.After(at) {
			// Older Go versions used a 365-day year for the end of the
			// last POSIX TZ segment. On December 31 of a leap year the
			// returned end can be past, with the offset still valid until
			// the next UTC year. Recheck the location at that boundary.
			change = at.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		}
		shift := time.Duration(offset) * time.Second
		a, b := wallStart.Add(-shift), wallEnd.Add(-shift)
		if a.Before(at) {
			a = at
		}
		if !change.IsZero() && b.After(change) {
			b = change
		}
		if a.Before(b) {
			if !start.IsZero() && a.Equal(end) {
				end = b
			} else if end.After(after) {
				return start, end
			} else {
				start, end = a, b
			}
		}
		if change.IsZero() {
			break
		}
		at = change
	}
	if end.After(after) {
		return start, end
	}
	return time.Time{}, time.Time{}
}

// Next returns the first occurrence strictly after the supplied instant.
// Both simulation and live dispatch share this clock and skip stale periods
// in constant time, without replaying every missed occurrence after a sleep.
func (p *AppearancePlan) Next(after time.Time) time.Time {
	switch p.Rule.Mode {
	case "once":
		if p.Start.After(after) {
			return p.Start
		}
		return time.Time{}
	case "interval", "random":
		if p.Calendar == nil {
			return p.nextPoint(p.Start, after)
		}
	case "calendar":
		start, end := p.Calendar.Window(after)
		if !end.IsZero() && !start.After(after) {
			start, _ = p.Calendar.Window(end)
		}
		return start
	default:
		return time.Time{}
	}
	search := after
	if p.Start.After(search) {
		search = p.Start
	}
	// A partial current window can have no more occurrences. Every complete
	// subsequent window starts with an occurrence of its own.
	for range 2 {
		start, end := p.Calendar.Window(search)
		if start.IsZero() {
			return time.Time{}
		}
		if p.Start.After(start) {
			start = p.Start
		}
		next := p.nextPoint(start, after)
		if !next.IsZero() && next.Before(end) {
			return next
		}
		search = end
	}
	return time.Time{}
}

func (p *AppearancePlan) nextPoint(start, after time.Time) time.Time {
	if start.After(after) {
		return start
	}
	if p.Rule.Mode == "interval" {
		period := int64(p.Rule.IntervalSeconds)
		steps := (after.Unix() - start.Unix()) / period
		point := time.Unix(start.Unix()+steps*period, int64(start.Nanosecond())).In(start.Location())
		if !point.After(after) {
			point = point.Add(time.Duration(period) * time.Second)
		}
		return point
	}
	// Alternate two complementary gaps. The first is independently selected
	// per ID and pair, the second completes the fixed pair length. Both gaps
	// lie in [min,max], and arbitrary dates require no RNG state or iteration.
	minGap, maxGap := int64(p.Rule.MinIntervalSeconds), int64(p.Rule.MaxIntervalSeconds)
	pair := minGap + maxGap
	index := (after.Unix() - start.Unix()) / pair
	base := start.Unix() + index*pair
	point := time.Unix(base, int64(start.Nanosecond())).In(start.Location())
	if point.After(after) {
		return point
	}
	hash := fnv.New64a()
	hash.Write([]byte(p.Rule.ID))
	seed := hash.Sum64() ^ uint64(base)
	seed = (seed ^ (seed >> 30)) * 0xbf58476d1ce4e5b9
	seed = (seed ^ (seed >> 27)) * 0x94d049bb133111eb
	gap := minGap + int64((seed^(seed>>31))%uint64(maxGap-minGap+1))
	if middle := point.Add(time.Duration(gap) * time.Second); middle.After(after) {
		return middle
	}
	return point.Add(time.Duration(pair) * time.Second)
}
