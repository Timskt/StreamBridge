package app

import (
	"time"

	"streambridge/internal/media"
)

// SourceHistorySnapshotUnits reads an existing base input's encoded history.
// It never subscribes to media and never starts an idle source.
func (g *Gateway) SourceHistorySnapshotUnits(sourceID string, at, now time.Time) ([]media.AccessUnit, bool, error) {
	g.mu.Lock()
	var history *media.HistoryRing
	if in := g.inputs[sourceID]; in != nil && in.source != nil {
		history = in.source.History
	}
	g.mu.Unlock()
	if history == nil {
		return nil, false, nil
	}
	units, fits := history.SnapshotVideoAt(at, now, 15*time.Second, 24<<20, 240)
	if !fits {
		return nil, true, ErrHistoryReplayLimit
	}
	return units, true, nil
}
