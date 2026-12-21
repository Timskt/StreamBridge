package gb28181

import (
	"maps"
	"slices"
	"time"

	"streambridge/internal/status"
)

// The registration mutex spans network exchanges. Publish the last result
// separately so polling can still observe an expiring lease during a retry.
type registrationStatus struct {
	expires  time.Time
	retrying bool
}

func (t *targetState) snapshot(now time.Time, sessions int) status.Target {
	target := status.Target{ID: t.cfg.ID, DeviceID: t.cfg.DeviceID, State: "registering", Sessions: sessions}
	target.Generation = t.generation
	target.VideoFrames = t.videoFrames.Load()
	target.Bytes = t.bytesSent.Load()
	target.PTS90k = int64(t.lastPTS.Load())
	if last := t.lastVideoSent.Load(); !last.IsZero() {
		target.LastSentSeconds = max(0, int64(now.Sub(last)/time.Second))
	}
	registration := t.registration.Load()
	if registration == nil {
		return target
	}
	target.State = "retrying"
	if remaining := registration.expires.Sub(now); remaining > 0 {
		target.ExpiresIn = int64((remaining + time.Second - 1) / time.Second)
		if !registration.retrying {
			target.State = "registered"
		}
	}
	return target
}

// AddSourceStatus associates a local status reader with a configured source.
func (m *Manager) AddSourceStatus(id string, read func() status.Source) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sourceReaders == nil {
		m.sourceReaders = make(map[string]func() status.Source)
	}
	m.sourceReaders[id] = read
}

// Snapshot follows the configured target order and calls each source reader
// once, outside the manager and dialog locks.
func (m *Manager) Snapshot() status.Snapshot {
	m.mu.Lock()
	running := m.ctx != nil && !m.stopping && m.ctx.Err() == nil
	targets := slices.Clone(m.targets)
	readers := maps.Clone(m.sourceReaders)
	m.mu.Unlock()

	var counts map[*targetState]sessionStats
	if m.dialogs != nil {
		counts = m.dialogs.sessionCounts()
	}
	now := time.Now()
	sources := make([]status.Source, 0, len(readers))
	indices := make(map[string]int, len(readers))
	for _, target := range targets {
		id := target.sourceID
		index, exists := indices[id]
		if !exists {
			source := status.Source{State: "idle", LastFrameSeconds: -1}
			if read := readers[id]; read != nil {
				source = read()
			}
			source.ID = id
			source.Sessions = 0
			source.Targets = nil
			index = len(sources)
			indices[id] = index
			sources = append(sources, source)
		}
		source := &sources[index]
		count := counts[target]
		source.Sessions += count.active
		output := target.snapshot(now, count.active)
		output.QueuedFrames = count.queued
		output.FirstFrameWait = count.wait
		output.FirstVideoMS = count.firstVideoMS
		output.VideoGap = count.gap
		output.MaxVideoGapMS = count.maxVideoGapMS
		if !count.since.IsZero() {
			output.ConnectedSeconds = max(0, int64(now.Sub(count.since)/time.Second))
		}
		source.Targets = append(source.Targets, output)
	}
	return status.Snapshot{Running: running, Sources: sources}
}
