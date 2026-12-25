package media

import (
	"slices"
	"sync"
	"time"
)

// HistoryLimits bounds the optional in-memory time-shift cache. The cache owns
// cloned codec payloads and evicts by age, frame count and bytes. It is meant
// for short incident context, not unbounded recording.
type HistoryLimits struct {
	MaxAge    time.Duration
	MaxBytes  int
	MaxFrames int
}

// HistoryStats describes the retained cache without exposing payloads.
type HistoryStats struct {
	Frames    int
	Bytes     int
	Oldest    time.Time
	Newest    time.Time
	Video     int
	Audio     int
	Keyframes int
}

type historyEntry struct {
	unit  AccessUnit
	bytes int
}

// HistoryRing is safe for one producer and concurrent snapshot readers. Every
// returned AccessUnit owns independent NALU and payload buffers. Add never
// retains caller-owned mutable slices.
type HistoryRing struct {
	mu      sync.RWMutex
	limits  HistoryLimits
	entries []historyEntry
	bytes   int
}

func NewHistoryRing(limits HistoryLimits) *HistoryRing {
	return &HistoryRing{limits: limits}
}

func (r *HistoryRing) Limits() HistoryLimits {
	if r == nil {
		return HistoryLimits{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.limits
}

// Add appends one unit and immediately evicts entries outside every configured
// bound. Zero limits disable the corresponding bound. Units larger than the
// byte budget are dropped so a single AU can never make the cache unbounded.
func (r *HistoryRing) Add(unit AccessUnit) bool {
	if r == nil {
		return false
	}
	copyUnit := cloneAccessUnit(unit)
	entry := historyEntry{unit: copyUnit, bytes: accessUnitBytes(copyUnit)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limits.MaxBytes > 0 && entry.bytes > r.limits.MaxBytes {
		return false
	}
	r.entries = append(r.entries, entry)
	r.bytes += entry.bytes
	r.evictLocked(copyUnit.Received)
	return true
}

// SnapshotSince returns entries at or after since. If the first video entry is
// not a random-access unit, it starts at the next random-access unit and keeps
// audio only from that point onward. This makes a caller's replay start
// decodable without pretending that a P-frame can be an independent keyframe.
func (r *HistoryRing) SnapshotSince(since time.Time) []AccessUnit {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	start := len(r.entries)
	for i, entry := range r.entries {
		if !entry.unit.Received.Before(since) {
			start = i
			break
		}
	}
	if start == len(r.entries) {
		return nil
	}
	keyframe := -1
	videoSeen := false
	for i := start; i < len(r.entries); i++ {
		unit := r.entries[i].unit
		if unit.IsVideo() {
			videoSeen = true
			if unit.Random {
				keyframe = i
				break
			}
		}
	}
	if videoSeen && keyframe < 0 {
		return nil
	}
	if keyframe >= 0 {
		start = keyframe
	}
	result := make([]AccessUnit, 0, len(r.entries)-start)
	for _, entry := range r.entries[start:] {
		result = append(result, cloneAccessUnit(entry.unit))
	}
	return result
}

func (r *HistoryRing) SnapshotAll() []AccessUnit {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]AccessUnit, 0, len(r.entries))
	for _, entry := range r.entries {
		result = append(result, cloneAccessUnit(entry.unit))
	}
	return result
}

func (r *HistoryRing) Stats() HistoryStats {
	if r == nil {
		return HistoryStats{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	stats := HistoryStats{Frames: len(r.entries), Bytes: r.bytes}
	if len(r.entries) == 0 {
		return stats
	}
	stats.Oldest = r.entries[0].unit.Received
	stats.Newest = r.entries[len(r.entries)-1].unit.Received
	for _, entry := range r.entries {
		if entry.unit.IsVideo() {
			stats.Video++
			if entry.unit.Random {
				stats.Keyframes++
			}
		} else if entry.unit.IsAudio() {
			stats.Audio++
		}
	}
	return stats
}

func (r *HistoryRing) evictLocked(newest time.Time) {
	for len(r.entries) > 0 {
		oldest := r.entries[0].unit
		tooManyFrames := r.limits.MaxFrames > 0 && len(r.entries) > r.limits.MaxFrames
		tooManyBytes := r.limits.MaxBytes > 0 && r.bytes > r.limits.MaxBytes
		tooOld := r.limits.MaxAge > 0 && !oldest.Received.IsZero() && !newest.IsZero() && newest.Sub(oldest.Received) > r.limits.MaxAge
		if !tooManyFrames && !tooManyBytes && !tooOld {
			return
		}
		r.bytes -= r.entries[0].bytes
		r.entries[0].unit = AccessUnit{}
		r.entries = r.entries[1:]
	}
	if len(r.entries) == 0 {
		r.entries = nil
		r.bytes = 0
	}
}

func accessUnitBytes(unit AccessUnit) int {
	bytes := len(unit.Payload)
	for _, nalu := range unit.NALUs {
		bytes += len(nalu)
	}
	return bytes
}

func cloneAccessUnit(unit AccessUnit) AccessUnit {
	copyUnit := unit
	copyUnit.Payload = slices.Clone(unit.Payload)
	if len(unit.NALUs) != 0 {
		copyUnit.NALUs = make([][]byte, len(unit.NALUs))
		for i, nalu := range unit.NALUs {
			copyUnit.NALUs[i] = slices.Clone(nalu)
		}
	}
	return copyUnit
}
