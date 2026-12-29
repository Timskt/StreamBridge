package media

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"time"
)

const maxPSFrameSize = MaxAccessUnitSize + (64 << 10)

type Subscriber struct {
	// Direct readers must Release each received frame. Prefer Frames.
	C      <-chan PSFrame
	Start  func()
	Stop   func()
	fanout *Fanout
	queue  *queueObservation
}

// SameSource compares physical fanouts, including across source replacement.
func (s Subscriber) SameSource(other Subscriber) bool {
	return s.fanout != nil && s.fanout == other.fanout
}

// BelongsTo rejects output from a replaced fanout, even if its generation
// number happens to equal the replacement's current generation.
func (s Subscriber) BelongsTo(f *Fanout) bool { return f != nil && s.fanout == f }

// Generation identifies the rendition that produced a derived image. It
// carries no reference to the source buffer and can outlive Release.
func (frame PSFrame) Generation() uint32 { return frame.generation }

// CurrentGeneration rejects delayed decoder output after a rendition flush.
func (s Subscriber) CurrentGeneration(generation uint32) bool {
	return s.fanout == nil || s.fanout.generation.Load() == generation
}

// Superseded rejects a frame taken from the queue before a rendition was
// flushed. In particular, negotiation may have blocked while an encoder
// restarted with updated privacy rules on the same fanout.
func (s Subscriber) Superseded(frame PSFrame) bool {
	return !s.CurrentGeneration(frame.generation)
}

// Frames lends a fresh payload for one iteration, including a loop that exits
// early on a write error. Queued frames are released separately by Stop.
func (s Subscriber) Frames(ctx context.Context) iter.Seq[PSFrame] {
	return func(yield func(PSFrame) bool) {
		var expired, requested bool
		for {
			select {
			case <-ctx.Done():
				return
			case frame, ok := <-s.C:
				if !ok {
					return
				}
				if ctx.Err() != nil {
					frame.Release()
					return
				}
				if s.Superseded(frame) || s.Expired(frame) {
					frame.Release()
					expired = expired || frame.lossRequiresRecovery()
					continue
				}
				if expired {
					frame.Discontinuity, frame.RecoveryRequired = true, true
					expired = false
				}
				// A blocked writer cannot use a fresh keyframe. Signal once it
				// resumes, and coalesce further drops until a keyframe arrives.
				if frame.Random {
					requested = false
				} else if frame.RecoveryRequired && !requested && s.fanout != nil {
					s.fanout.keyframeEpoch.Add(1)
					requested = true
				}
				more := yield(frame)
				frame.Release()
				if !more {
					return
				}
			}
		}
	}
}

type Limits struct {
	QueueSize   int
	QueueBytes  int
	MaxAge      time.Duration
	MaxSessions int
	// QueueFromPublish keeps capture time available for latency statistics,
	// while starting this downstream queue's clock at encoder output.
	QueueFromPublish bool
}

type Fanout struct {
	mu                sync.Mutex
	limits            Limits
	ps                branch
	units             branch
	active            atomic.Int32
	generation        atomic.Uint32
	latestPTS         atomic.Int64
	hasPTS            atomic.Bool
	audio             atomic.Pointer[audioFormat]
	keyframeEpoch     atomic.Uint64
	changed           chan struct{}
	overflows         atomic.Uint64
	oversized         atomic.Uint64
	rejectedOversized atomic.Uint64
}

type audioFormat struct {
	codec          Codec
	rate, channels int
}

type branch struct {
	active      atomic.Int32
	subscribers map[chan PSFrame]*queueObservation
	stats       QueueStats
	// Every non-empty queue contains a suffix of the same published frames.
	// Track byte offsets once per input, independent of the subscriber count.
	history []queueMark
	next    int
	total   uint64
}

type queueMark struct {
	start                 uint64
	deadline              time.Time
	protectedRandomAccess bool
}

func NewFanout(queueSize int) *Fanout {
	return NewLimitedFanout(Limits{QueueSize: queueSize})
}

func NewLimitedFanout(limits Limits) *Fanout {
	limits.QueueSize = max(1, limits.QueueSize)
	return &Fanout{limits: limits, changed: make(chan struct{}, 1)}
}

func (f *Fanout) Active() bool                   { return f.active.Load() > 0 }
func (f *Fanout) PSActive() bool                 { return f.ps.active.Load() > 0 }
func (f *Fanout) UnitsActive() bool              { return f.units.active.Load() > 0 }
func (f *Fanout) RequestKeyframe()               { f.keyframeEpoch.Add(1) }
func (f *Fanout) LastPTS() (int64, bool)         { return f.latestPTS.Load(), f.hasPTS.Load() }
func (f *Fanout) Generation() uint32             { return f.generation.Load() }
func (f *Fanout) KeyframeEpoch() uint64          { return f.keyframeEpoch.Load() }
func (f *Fanout) Changes() <-chan struct{}       { return f.changed }
func (f *Fanout) Overflows() uint64              { return f.overflows.Load() }
func (f *Fanout) OversizedFrames() uint64        { return f.oversized.Load() }
func (f *Fanout) RejectedOversizedUnits() uint64 { return f.rejectedOversized.Load() }

func (f *Fanout) notify() {
	select {
	case f.changed <- struct{}{}:
	default:
	}
}

func (f *Fanout) Subscribe(ctx context.Context) Subscriber {
	sub, ok := f.Reserve(ctx)
	if !ok {
		closed := make(chan PSFrame)
		close(closed)
		return Subscriber{C: closed, Start: func() {}, Stop: func() {}}
	}
	sub.Start()
	return sub
}

// Reserve counts pending calls toward the source limit without making them
// pull or buffer media. Start and Stop may race with context cancellation.
func (f *Fanout) Reserve(ctx context.Context) (Subscriber, bool) {
	return f.reserve(ctx, &f.ps)
}

func (f *Fanout) ReserveUnits(ctx context.Context) (Subscriber, bool) {
	return f.reserve(ctx, &f.units)
}

func (f *Fanout) SubscribeUnits(ctx context.Context) (Subscriber, bool) {
	sub, ok := f.ReserveUnits(ctx)
	if ok {
		sub.Start()
	}
	return sub, ok
}

func (f *Fanout) reserve(ctx context.Context, b *branch) (Subscriber, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limits.MaxSessions > 0 && len(f.ps.subscribers)+len(f.units.subscribers) >= f.limits.MaxSessions {
		return Subscriber{}, false
	}
	if b.subscribers == nil {
		b.subscribers = make(map[chan PSFrame]*queueObservation)
		b.history = make([]queueMark, f.limits.QueueSize)
	}
	queue := make(chan PSFrame, f.limits.QueueSize)
	observation := new(queueObservation)
	observation.live.Store(&liveQueue{fanout: f, branch: b, frames: queue})
	b.subscribers[queue] = observation // inactive until Start (TCP waits for ACK)
	start := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if observation.live.Load() != nil && !observation.active {
			observation.active = true
			b.active.Add(1)
			f.keyframeEpoch.Add(1)
			if f.active.Add(1) == 1 {
				f.notify()
			}
		}
	}
	stop := sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if observation.active {
			b.active.Add(-1)
			if f.active.Add(-1) == 0 {
				f.notify()
			}
		}
		delete(b.subscribers, queue)
		drain(queue)
		close(queue)
		observation.live.Store(nil)
		if len(b.subscribers) == 0 {
			// A dormant rendition keeps its cumulative counters, not the
			// peak-sized subscriber map or the queue timing ring.
			b.subscribers = nil
			b.history = nil
			b.next, b.total = 0, 0
		}
	})
	detach := context.AfterFunc(ctx, stop)
	return Subscriber{C: queue, Start: start, Stop: func() { detach(); stop() }, fanout: f, queue: observation}, true
}

func (f *Fanout) Publish(unit PSFrame) error {
	if len(unit.Payload) > maxPSFrameSize {
		recovery := unit.Codec != CodecG711A && unit.Codec != CodecG711U
		f.rejectOversized(&f.ps, recovery)
		return ErrAccessUnitTooLarge
	}
	f.publish(&f.ps, unit, len(unit.Payload))
	return nil
}

// PublishUnit takes ownership of the immutable codec buffers. With only GB
// consumers this path never allocates a frame or acquires the queue lock.
func (f *Fanout) PublishUnit(unit AccessUnit) error {
	if f.units.active.Load() == 0 {
		if unit.IsVideo() {
			f.latestPTS.Store(unit.PTS90k)
			f.hasPTS.Store(true)
		}
		return nil
	}
	size := unit.Size()
	if size > MaxAccessUnitSize {
		f.rejectOversized(&f.units, unit.IsVideo())
		return ErrAccessUnitTooLarge
	}
	if unit.IsVideo() {
		f.latestPTS.Store(unit.PTS90k)
		f.hasPTS.Store(true)
	}
	f.sendUnit(unit, size)
	return nil
}

// rejectOversized drops an access unit before it can enter a bounded queue.
// Only a lost video unit invalidates the decode chain and requests a keyframe.
func (f *Fanout) rejectOversized(b *branch, video bool) {
	f.rejectedOversized.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	b.stats.OversizedUnits++
	if video {
		f.keyframeEpoch.Add(1)
	}
	for queue, observation := range b.subscribers {
		if !observation.active {
			continue
		}
		observation.stats.OversizedUnits++
		loss := queueLoss{frames: 1}
		if video {
			loss = drain(queue)
			loss.frames++
			loss.video++
			loss.recovery = true
			observation.recovery = true
			f.overflows.Add(1) // preserve the legacy overflow counter
		}
		observation.stats.recordLoss(loss)
		b.stats.recordLoss(loss)
	}
}

func (f *Fanout) sendUnit(unit AccessUnit, size int) {
	discontinuity := unit.Discontinuity && unit.IsVideo()
	buffer := acquireAccessUnitBuffer(unit)
	frame := PSFrame{Unit: &buffer.unit, buffer: buffer, Codec: unit.Codec, Random: unit.Random, Marker: unit.IsVideo(), Timestamp90k: uint32(unit.PTS90k), Discontinuity: discontinuity, RecoveryRequired: discontinuity}
	f.publish(&f.units, frame, size)
	frame.Release()
}

func (f *Fanout) SetAudioFormat(codec Codec, rate, channels int) {
	f.audio.Store(&audioFormat{codec: codec, rate: rate, channels: channels})
}

func (f *Fanout) AudioFormat() (Codec, int, int) {
	if a := f.audio.Load(); a != nil {
		return a.codec, a.rate, a.channels
	}
	return "", 8000, 1
}

func (f *Fanout) AudioCodec() Codec {
	codec, _, _ := f.AudioFormat()
	return codec
}

func (f *Fanout) publish(b *branch, unit PSFrame, size int) {
	if b == &f.ps && unit.Unit != nil && unit.Marker {
		f.latestPTS.Store(unit.Unit.PTS90k)
		f.hasPTS.Store(true)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	unit.generation = f.generation.Load()
	// Establish every queued reference before any consumer can release it.
	// Start and Stop also hold mu, so active excludes pending TCP calls.
	if unit.buffer != nil {
		unit.buffer.refs.Add(b.active.Load())
	}
	var now time.Time
	if f.limits.MaxAge > 0 && unit.deadline.IsZero() {
		if !f.limits.QueueFromPublish && unit.Unit != nil && !unit.Unit.Received.IsZero() {
			unit.deadline = unit.Unit.Received.Add(f.limits.MaxAge)
		} else {
			now = time.Now()
			unit.deadline = now.Add(f.limits.MaxAge)
		}
	}
	oversized := f.limits.QueueBytes > 0 && size >= f.limits.QueueBytes
	protectedRandomAccess := oversized && unit.Random
	if oversized {
		f.oversized.Add(1)
	}
	for queue, observation := range b.subscribers {
		if !observation.active {
			continue
		}
		count := len(queue)
		if f.limits.MaxAge > 0 && count > 0 && count < f.limits.QueueSize && now.IsZero() {
			now = time.Now()
		}
		frame := unit
		if observation.recovery {
			frame.Discontinuity = true
			frame.RecoveryRequired = true
			observation.recovery = false
		}
		reason, queuedBytes := b.queueLimit(f.limits, count, size, now, unit.Random)
		if reason != withinLimits {
			// Only this goroutine produces while the lock is held. A consumer
			// may drain concurrently, so each receive must be non-blocking.
			loss := drain(queue)
			if loss.recovery {
				frame.Discontinuity = true
				frame.RecoveryRequired = true
			}
			f.overflows.Add(1)
			observation.stats.recordOverflow(reason)
			b.stats.recordOverflow(reason)
			count, queuedBytes = 0, 0
			reject := f.limits.QueueBytes > 0 && size > f.limits.QueueBytes && !unit.Random
			if reject {
				loss.add(frame)
				observation.recovery = loss.recovery
			}
			observation.stats.recordLoss(loss)
			b.stats.recordLoss(loss)
			if reject {
				frame.Release()
				continue
			}
		}
		queue <- frame
		if n := count + 1; n > observation.stats.PeakFrames {
			observation.stats.PeakFrames = n
			b.stats.PeakFrames = max(b.stats.PeakFrames, n)
		}
		if n := queuedBytes + uint64(size); n > observation.stats.PeakBytes {
			observation.stats.PeakBytes = n
			b.stats.PeakBytes = max(b.stats.PeakBytes, n)
		}
	}
	if len(b.history) != 0 {
		b.history[b.next] = queueMark{start: b.total, deadline: unit.deadline, protectedRandomAccess: protectedRandomAccess}
		b.next++
		if b.next == len(b.history) {
			b.next = 0
		}
		b.total += uint64(size)
	}
}

// DiscardQueued drops references after a rendition stops or changes. The
// queue and active counts remain valid for existing subscribers.
func (f *Fanout) DiscardQueued() {
	f.Flush()
}

func (f *Fanout) Flush() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generation.Add(1)
	for _, b := range []*branch{&f.ps, &f.units} {
		for queue, observation := range b.subscribers {
			drain(queue)
			observation.recovery = true
		}
	}
}

// Only a missing picture or an earlier recovery boundary invalidates video.
// Treat untyped PS payloads conservatively, as they can carry either track.
func (p PSFrame) lossRequiresRecovery() bool {
	return p.RecoveryRequired || p.Discontinuity || p.Codec != CodecG711A && p.Codec != CodecG711U
}

func drain(queue chan PSFrame) (loss queueLoss) {
	for {
		select {
		case frame, ok := <-queue:
			if !ok {
				return
			}
			loss.add(frame)
			frame.Release()
		default:
			return
		}
	}
}

func (f *branch) queueLimit(limits Limits, count, incoming int, now time.Time, randomAccess bool) (overflowReason, uint64) {
	if count == limits.QueueSize {
		return frameLimit, 0
	}
	if count == 0 {
		if limits.QueueBytes > 0 && incoming > limits.QueueBytes && !randomAccess {
			return byteLimit, 0
		}
		return withinLimits, 0
	}
	oldest := f.next - count
	if oldest < 0 {
		oldest += len(f.history)
	}
	mark := f.history[oldest]
	if !mark.deadline.IsZero() && !now.Before(mark.deadline) {
		return ageLimit, 0
	}
	actualBytes := f.total - mark.start
	budget := uint64(limits.QueueBytes)
	if budget == 0 {
		return withinLimits, actualBytes
	}
	queued := actualBytes
	// A single budget-sized random-access frame is always admissible. Give the
	// frames behind it their regular budget so they don't immediately evict
	// the only picture from which decoding can restart.
	if mark.protectedRandomAccess {
		if randomAccess && incoming >= limits.QueueBytes {
			return byteLimit, 0
		}
		queued = 0
		if count > 1 {
			oldest++
			if oldest == len(f.history) {
				oldest = 0
			}
			queued = f.total - f.history[oldest].start
		}
	}
	if queued+uint64(incoming) > budget {
		return byteLimit, 0
	}
	return withinLimits, actualBytes
}

func (p PSFrame) Expired() bool {
	return !p.deadline.IsZero() && !time.Now().Before(p.deadline)
}
