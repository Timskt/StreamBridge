package gb28181

import (
	"maps"
	"slices"
	"sort"
	"time"

	"streambridge/internal/status"
)

// The registration mutex spans network exchanges. Publish the last result
// separately so polling can still observe an expiring lease during a retry.
type registrationStatus struct {
	expires  time.Time
	retrying bool
}

// Registration and Catalog can complete concurrently. Copy only on a SIP
// event so the monitor can keep a pointer to each version in its history.
func (t *targetState) updateSignaling(change func(*status.GBSignaling)) {
	for {
		current := t.signaling.Load()
		var next status.GBSignaling
		if current != nil {
			next = *current
		}
		change(&next)
		if t.signaling.CompareAndSwap(current, &next) {
			return
		}
	}
}

// The routing configuration can change without replacing the registration.
// Publish a copy of its display fields without mutating the SIP configuration.
type targetRouteStatus struct {
	name            string
	filter          string
	virtualChannels []string
}

type inviteRejection struct {
	reason string
	when   int64
}

func (t *targetState) rejectInvite(reason string) {
	t.lastRejection.Store(&inviteRejection{reason: reason, when: time.Now().Unix()})
	t.rejected.Add(1)
}

func (t *targetState) snapshot(now time.Time, sessions int) status.Target {
	target := status.Target{ID: t.cfg.ID, DeviceID: t.cfg.DeviceID, State: "registering", Sessions: sessions}
	if policy := t.playbackPolicy.Load(); policy != nil {
		target.GBPlaybackPolicy = *policy
	}
	if route := t.routeStatus.Load(); route != nil {
		target.Filter = route.filter
		target.VirtualChannels = slices.Clone(route.virtualChannels)
	}
	target.Signaling = t.signaling.Load()
	target.Invites = t.invites.Load()
	target.Accepted = t.accepted.Load()
	target.Rejected = t.rejected.Load()
	if last := t.lastRejection.Load(); last != nil {
		target.LastRejection, target.LastRejectUnix = last.reason, last.when
	}
	target.Confirmed = t.confirmed.Load()
	target.ACKTimeouts = t.ackTimeouts.Load()
	target.MediaErrors = t.mediaErrors.Load()
	target.Generation = t.generation
	target.VideoFrames = t.videoFrames.Load()
	target.Bytes = t.bytesSent.Load()
	target.PTS90k = int64(t.lastPTS.Load())
	if t.disabled.Load() {
		target.State = "disabled"
		return target
	}
	if t.cfg.Schedule != nil && !t.active.Load() {
		target.State = "scheduled"
		return target
	}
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
// once, outside the manager and dialog locks. Published playback rows and
// their fields are immutable and may be shared across snapshots.
func (m *Manager) Snapshot() status.Snapshot {
	m.mu.Lock()
	running := m.ctx != nil && !m.stopping && m.ctx.Err() == nil
	targets := slices.Clone(m.targets)
	readers := maps.Clone(m.sourceReaders)
	m.mu.Unlock()

	now := time.Now()
	var counts map[*targetState]sessionStats
	if m.dialogs != nil {
		counts = m.dialogs.sessionCounts(now, len(targets))
	}
	sources := make([]status.Source, 0, len(readers))
	indices := make(map[string]int, len(readers))
	sizes := make(map[string]int, len(readers))
	for _, target := range targets {
		sizes[target.sourceID]++
	}
	// Sub-slice one allocation with exact capacities. Targets from different
	// sources may be interleaved in registration order.
	outputs := make([]status.Target, len(targets))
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
			n := sizes[id]
			source.Targets = outputs[:0:n]
			outputs = outputs[n:]
			index = len(sources)
			indices[id] = index
			sources = append(sources, source)
		}
		source := &sources[index]
		count := counts[target]
		source.Sessions += count.active
		output := target.snapshot(now, count.active)
		output.PlaybackSample = count.playback
		if count.active > 0 {
			output.Confirmed = count.confirmed
		}
		output.PendingACKs = count.pending
		output.AwaitingFirstVideo = count.awaitingVideo
		output.QueuedFrames = count.queued
		output.QueuePeakFrames = count.queuePeakFrames
		output.TCPWriteMS = count.tcpWriteMS
		output.MaxTCPWriteMS = count.maxTCPWriteMS
		output.TCPSlowWrites = count.tcpSlowWrites
		output.FirstFrameWait = count.wait
		output.FirstVideoMS = count.firstVideoMS
		output.VideoGap = count.gap
		output.MaxVideoGapMS = count.maxVideoGapMS
		if !count.since.IsZero() {
			output.ConnectedSeconds = max(0, int64(now.Sub(count.since)/time.Second))
		}
		source.Targets = append(source.Targets, output)
	}
	// Include RTSP-only inputs even when mixed with GB sources. Keep the
	// established GB ordering and make the remaining entries deterministic.
	var local []string
	for id := range readers {
		if _, ok := indices[id]; !ok {
			local = append(local, id)
		}
	}
	sort.Strings(local)
	for _, id := range local {
		if read := readers[id]; read != nil {
			s := read()
			s.ID = id
			s.Targets = []status.Target{}
			sources = append(sources, s)
		}
	}
	return status.Snapshot{Running: running, Sources: sources, Playbacks: m.playbacks.snapshot(now),
		UnmatchedInvites: m.unmatchedInvites.Load(), OversizedInvites: m.oversizedInvites.Load(), ReceivedACKs: m.receivedACKs.Load()}
}
