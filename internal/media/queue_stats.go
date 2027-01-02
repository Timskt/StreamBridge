package media

import "sync/atomic"

// QueueStats is a payload-free view of one queue or a fanout branch. Branch
// depths sum subscribers, while peaks are the largest single queue sampled.
type QueueStats struct {
	QueuedFrames   int    `json:"queued_frames"`
	PeakFrames     int    `json:"peak_frames"`
	PeakBytes      uint64 `json:"peak_bytes"`
	Overflows      uint64 `json:"overflows"`
	FrameOverflows uint64 `json:"frame_overflows"`
	ByteOverflows  uint64 `json:"byte_overflows"`
	AgeOverflows   uint64 `json:"age_overflows"`
	OversizedUnits uint64 `json:"oversized_units"`
	ExpiredFrames  uint64 `json:"expired_frames"`
	DroppedFrames  uint64 `json:"dropped_frames"`
	DroppedVideo   uint64 `json:"dropped_video"`
	RecoveryEvents uint64 `json:"recovery_events"`
}

// Accumulate merges independent queues or consecutive subscriptions. The
// caller supplies zero depth for retired subscriptions.
func (q *QueueStats) Accumulate(other QueueStats) {
	q.QueuedFrames += other.QueuedFrames
	q.PeakFrames = max(q.PeakFrames, other.PeakFrames)
	q.PeakBytes = max(q.PeakBytes, other.PeakBytes)
	q.Overflows += other.Overflows
	q.FrameOverflows += other.FrameOverflows
	q.ByteOverflows += other.ByteOverflows
	q.AgeOverflows += other.AgeOverflows
	q.OversizedUnits += other.OversizedUnits
	q.ExpiredFrames += other.ExpiredFrames
	q.DroppedFrames += other.DroppedFrames
	q.DroppedVideo += other.DroppedVideo
	q.RecoveryEvents += other.RecoveryEvents
}

// QueueMonitor can outlive a subscription. Stop severs its only references
// to the fanout and the channel and leaves an immutable counter snapshot.
type QueueMonitor struct{ state *queueObservation }

type queueObservation struct {
	live     atomic.Pointer[liveQueue]
	stats    QueueStats // guarded by live.fanout.mu until live is nil
	active   bool
	recovery bool
	// Only the single AU reader feeding an encoded rendition sets this.
	// Cleared with live so historical queue monitors cannot retain media.
	rendition *Fanout
}

type liveQueue struct {
	fanout *Fanout
	branch *branch
	frames <-chan PSFrame
}

func (m QueueMonitor) QueueStats() QueueStats {
	if m.state == nil {
		return QueueStats{}
	}
	if live := m.state.live.Load(); live != nil {
		live.fanout.mu.Lock()
		defer live.fanout.mu.Unlock()
		stats := m.state.stats
		stats.QueuedFrames = len(live.frames)
		return stats
	}
	return m.state.stats
}

func (s Subscriber) QueueMonitor() QueueMonitor { return QueueMonitor{s.queue} }
func (s Subscriber) QueueStats() QueueStats     { return s.QueueMonitor().QueueStats() }

// Expired tests the deadline and counts the discarded frame. Direct readers
// should call it once, only when an expired frame will be dropped.
func (s Subscriber) Expired(frame PSFrame) bool {
	if !frame.Expired() {
		return false
	}
	if s.queue != nil {
		s.recordExpiry(frame)
	}
	return true
}

func (s Subscriber) recordExpiry(frame PSFrame) {
	live := s.queue.live.Load()
	if live == nil {
		return
	}
	live.fanout.mu.Lock()
	defer live.fanout.mu.Unlock()
	if s.queue.live.Load() == nil {
		return
	}
	var loss queueLoss
	loss.add(frame)
	s.queue.stats.ExpiredFrames++
	live.branch.stats.ExpiredFrames++
	s.queue.stats.recordLoss(loss)
	live.branch.stats.recordLoss(loss)
}

func (f *Fanout) PSQueueStats() QueueStats { return f.queueStats(&f.ps) }
func (f *Fanout) AUQueueStats() QueueStats { return f.queueStats(&f.units) }

func (f *Fanout) queueStats(b *branch) QueueStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	stats := b.stats
	for queue := range b.subscribers {
		stats.QueuedFrames += len(queue)
	}
	return stats
}

type queueLoss struct {
	frames, video uint64
	recovery      bool
}

func (l *queueLoss) add(frame PSFrame) {
	l.frames++
	if frame.Codec != CodecG711A && frame.Codec != CodecG711U {
		l.video++
	}
	l.recovery = l.recovery || frame.lossRequiresRecovery()
}

func (q *QueueStats) recordLoss(loss queueLoss) {
	q.DroppedFrames += loss.frames
	q.DroppedVideo += loss.video
	if loss.recovery {
		q.RecoveryEvents++
	}
}

type overflowReason uint8

const (
	withinLimits overflowReason = iota
	frameLimit
	byteLimit
	ageLimit
)

func (q *QueueStats) recordOverflow(reason overflowReason) {
	q.Overflows++
	switch reason {
	case frameLimit:
		q.FrameOverflows++
	case byteLimit:
		q.ByteOverflows++
	case ageLimit:
		q.AgeOverflows++
	}
}
