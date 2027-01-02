package media

import "time"

// SnapshotVideoAt copies just the video units needed to decode the last
// captured frame at or before at. Entries are appended in capture order by
// the RTSP input. A missing/expired random-access point yields an empty result.
// Oversized groups are rejected before cloning.
func (r *HistoryRing) SnapshotVideoAt(at, now time.Time, maxAge time.Duration, maxBytes, maxFrames int) ([]AccessUnit, bool) {
	r.mu.RLock()
	units, fits := r.videoAtLocked(at, now, maxAge, maxBytes, maxFrames)
	r.mu.RUnlock()
	for i := range units {
		if units[i].PTS90k < units[0].DTS90k || i > 0 && units[i].DTS90k <= units[i-1].DTS90k {
			return nil, true
		}
	}
	// Add clones payloads before publication and eviction only clears the ring's
	// references. Copy the retained payloads outside the producer's lock.
	for i := range units {
		units[i] = cloneAccessUnit(units[i])
	}
	return units, fits
}

func (r *HistoryRing) videoAtLocked(at, now time.Time, maxAge time.Duration, maxBytes, maxFrames int) ([]AccessUnit, bool) {
	lo, hi := 0, len(r.entries)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if r.entries[mid].unit.Received.After(at) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	end := lo - 1
	for end >= 0 && !r.entries[end].unit.IsVideo() {
		end--
	}
	if end < 0 || len(r.entries[end].unit.NALUs) == 0 || r.entries[end].unit.Received.IsZero() {
		return nil, true
	}
	selected := r.entries[end].unit
	videoCount := 0
	for i := end; i >= 0; i-- {
		unit := r.entries[i].unit
		if !unit.IsVideo() || len(unit.NALUs) == 0 || unit.Received.IsZero() {
			continue
		}
		if unit.Codec != selected.Codec || unit.Placeholder || r.limits.MaxAge > 0 && now.Sub(unit.Received) > r.limits.MaxAge {
			return nil, true
		}
		size := unit.Size()
		if selected.Received.Sub(unit.Received) > maxAge || videoCount >= maxFrames || size > MaxAccessUnitSize || size > maxBytes {
			return nil, false
		}
		maxBytes -= size
		videoCount++
		if unit.Random {
			units := make([]AccessUnit, 0, videoCount)
			for _, entry := range r.entries[i : end+1] {
				if entry.unit.IsVideo() && len(entry.unit.NALUs) != 0 && !entry.unit.Received.IsZero() {
					units = append(units, entry.unit)
				}
			}
			return units, true
		}
		if unit.Discontinuity {
			return nil, true
		}
	}
	return nil, true
}
