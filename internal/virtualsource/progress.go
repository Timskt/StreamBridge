//go:build !lite && !liteweb

package virtualsource

import "time"

// Progress records only the main program. Operator locks, inserts, preview
// clocks and the contents of live camera frames are deliberately ephemeral.
type Progress struct {
	ResumeNS int64 `json:"resume_ns,omitempty"`
	OriginNS int64 `json:"advance_origin_ns,omitempty"`
}

func (p Progress) Valid(now time.Time) bool {
	const maxAge = 100 * 365 * 24 * time.Hour
	if p.ResumeNS != 0 {
		return p.OriginNS == 0 && p.ResumeNS > 0 && p.ResumeNS <= int64(maxAge)
	}
	age := now.Sub(time.Unix(0, p.OriginNS))
	return p.OriginNS > 0 && age >= 0 && age <= maxAge
}

// Progress is a single atomic read. A position is committed after the first
// complete picture is published, never by a seek, preflight or queued start.
func (s *Source) Progress() Progress {
	switch s.spec.Clock {
	case "resume":
		return Progress{ResumeNS: s.progress.Load()}
	case "advance":
		return Progress{OriginNS: s.progress.Load()}
	}
	return Progress{}
}

// RestoreProgress must run before Run. Rebuild a monotonic anchor for the
// advancing clock, including the time spent offline exactly once.
func (s *Source) RestoreProgress(p Progress, now time.Time) bool {
	if !p.Valid(now) {
		return false
	}
	switch {
	case s.spec.Clock == "resume" && p.ResumeNS > 0:
		s.progress.Store(p.ResumeNS)
		s.programPosition.Store(p.ResumeNS)
	case s.spec.Clock == "advance" && p.OriginNS > 0:
		s.programStart = now.Add(-now.Sub(time.Unix(0, p.OriginNS)))
		s.progress.Store(p.OriginNS)
	default:
		return false
	}
	return true
}
