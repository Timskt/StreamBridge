package media

import (
	"context"
	"errors"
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
		done := s.fanout.ViewerDone()
		for {
			frame, ok := s.nextFrame(ctx, done)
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

func (s Subscriber) nextFrame(ctx context.Context, done <-chan struct{}) (PSFrame, bool) {
	select {
	case <-ctx.Done():
		return PSFrame{}, false
	case frame, ok := <-s.C:
		return frame, ok
	case <-done:
		// The private producer has exited. Drain any frames already published
		// without waiting for Stop to close the subscription.
		select {
		case frame, ok := <-s.C:
			return frame, ok
		default:
			return PSFrame{}, false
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
	generationMu      sync.RWMutex
	derived           map[*generationLink]struct{}
	limits            Limits
	ps                branch
	units             branch
	pendingPS         int
	active            atomic.Int32
	generation        atomic.Uint32
	latestPTS         atomic.Int64
	hasPTS            atomic.Bool
	audio             atomic.Pointer[audioFormat]
	keyframeEpoch     atomic.Uint64
	delivery          atomic.Pointer[deliveryClocks]
	viewer            *viewerFactory
	viewerDone        <-chan struct{}
	changed           chan struct{}
	paths             *inputPaths
	overflows         atomic.Uint64
	oversized         atomic.Uint64
	rejectedOversized atomic.Uint64
}

// Only a source with distinct primary and backup paths announces them.
// A path change is a retry hint, not a guarantee that video is available.
type inputPaths struct {
	backup  bool
	changed chan struct{}
}

// AnnounceInputPath wakes all waiting renditions on a switch. The first
// announcement and reconnects to the same path do not interrupt backoff.
func (f *Fanout) AnnounceInputPath(backup bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paths == nil {
		f.paths = &inputPaths{backup: backup}
		return
	}
	if f.paths.backup == backup {
		return
	}
	f.paths.backup = backup
	if f.paths.changed != nil {
		close(f.paths.changed)
		f.paths.changed = nil
	}
}

// WatchInputPath returns a shared, one-shot notification. It does not count
// as demand, reserve a session, request a keyframe or retain any media.
func (f *Fanout) WatchInputPath() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paths == nil {
		return nil
	}
	if f.paths.changed == nil {
		f.paths.changed = make(chan struct{})
	}
	return f.paths.changed
}

type viewerFactory struct {
	audio  string
	video  Codec
	create func(context.Context) (*Fanout, func(), error)
}

// SetViewerFactory is only called at construction, before publishing the
// route. Such a route describes the media but each viewer owns its own clock.
func (f *Fanout) SetViewerFactory(audio string, create func(context.Context) (*Fanout, func(), error), videoCodec ...string) {
	video := CodecH264
	if len(videoCodec) > 0 && videoCodec[0] == "h265" {
		video = CodecH265
	}
	f.viewer = &viewerFactory{audio: audio, video: video, create: create}
}

func (f *Fanout) HasViewerFactory() bool { return f != nil && f.viewer != nil }

func (f *Fanout) ViewerVideo() Codec {
	if !f.HasViewerFactory() {
		return ""
	}
	return f.viewer.video
}

func (f *Fanout) ViewerAudio() string {
	if !f.HasViewerFactory() {
		return ""
	}
	return f.viewer.audio
}

func (f *Fanout) NewViewer(ctx context.Context) (*Fanout, func(), error) {
	if !f.HasViewerFactory() {
		return nil, nil, errors.New("source does not support private playback")
	}
	return f.viewer.create(ctx)
}

// SetViewerDone is called only by a private viewer factory, before returning
// its per-session fanout. A shared route has no individual program lifetime.
func (f *Fanout) SetViewerDone(done <-chan struct{}) { f.viewerDone = done }

// ViewerDone closes when a private program ends or its worker is canceled.
// Transports still own their subscriptions and must Stop them on every exit.
// It is nil for ordinary fanouts and the parent factory.
func (f *Fanout) ViewerDone() <-chan struct{} {
	if f == nil {
		return nil
	}
	return f.viewerDone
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

// Reserve allocates a PS subscription and counts it toward the source limit.
// Start and Stop may race with context cancellation.
func (f *Fanout) Reserve(ctx context.Context) (Subscriber, bool) {
	return f.reserve(ctx, &f.ps)
}

// PSReservation owns a source slot without allocating a queue, requesting a
// keyframe or participating in publisher iteration. Always release it or
// activate it once. Context cancellation also releases the slot.
type PSReservation struct {
	fanout *Fanout
	ctx    context.Context
	detach func() bool // protected by fanout.mu, nil after release or activation
}

// ReservePS counts a pending session against the same limit as PS and AU
// subscribers. It allocates neither a frame channel nor a timing ring.
func (f *Fanout) ReservePS(ctx context.Context) (*PSReservation, bool) {
	if f.HasViewerFactory() {
		return nil, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if ctx.Err() != nil || f.atCapacityLocked() {
		return nil, false
	}
	r := &PSReservation{fanout: f, ctx: ctx}
	f.pendingPS++
	r.detach = context.AfterFunc(ctx, r.Release)
	return r, true
}

// Activate transfers the reserved slot to an active subscriber without
// releasing it to competing PS or AU consumers. The caller owns Stop.
func (r *PSReservation) Activate() (Subscriber, bool) {
	f := r.fanout
	f.mu.Lock()
	defer f.mu.Unlock()
	if !r.releaseLocked() || r.ctx.Err() != nil {
		return Subscriber{}, false
	}
	sub := f.reserveLocked(r.ctx, &f.ps)
	f.startLocked(&f.ps, sub.queue)
	return sub, true
}

func (r *PSReservation) Release() {
	r.fanout.mu.Lock()
	defer r.fanout.mu.Unlock()
	r.releaseLocked()
}

func (r *PSReservation) releaseLocked() bool {
	if r.detach == nil {
		return false
	}
	r.detach()
	r.detach = nil
	r.fanout.pendingPS--
	return true
}

func (f *Fanout) atCapacityLocked() bool {
	return f.limits.MaxSessions > 0 && f.pendingPS+len(f.ps.subscribers)+len(f.units.subscribers) >= f.limits.MaxSessions
}

func (f *Fanout) ReserveUnits(ctx context.Context) (Subscriber, bool) {
	return f.reserve(ctx, &f.units)
}

func (f *Fanout) SubscribeUnits(ctx context.Context) (Subscriber, bool) {
	return f.SubscribeRendition(ctx, nil)
}

// SubscribeRendition identifies the filter consuming this AU queue. Other
// readers have no downstream fanout and cannot participate in a handoff.
func (f *Fanout) SubscribeRendition(ctx context.Context, output *Fanout) (Subscriber, bool) {
	if f.HasViewerFactory() || f == output {
		return Subscriber{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.atCapacityLocked() || ctx.Err() != nil {
		return Subscriber{}, false
	}
	sub := f.reserveLocked(ctx, &f.units)
	sub.queue.rendition = output
	f.startLocked(&f.units, sub.queue)
	return sub, true
}

// ResumeDirectPS is for a dialog explicitly rebound to the unfiltered source
// after stopping its old output subscription. A filter can take time to drain
// FFmpeg after the last viewer leaves. Reuse only that idle filter's slot.
func (f *Fanout) ResumeDirectPS(ctx context.Context, retired Subscriber) (Subscriber, bool) {
	output := retired.fanout
	if output == nil || output == f || retired.queue == nil || retired.queue.live.Load() != nil || f.HasViewerFactory() {
		return Subscriber{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if ctx.Err() != nil {
		return Subscriber{}, false
	}
	if !f.atCapacityLocked() {
		// The encoder finished releasing its queue before we acquired mu.
		sub := f.reserveLocked(ctx, &f.ps)
		f.startLocked(&f.ps, sub.queue)
		return sub, true
	}
	for queue, reader := range f.units.subscribers {
		if reader.rendition != output || !reader.active || output.Active() {
			continue
		}
		// No nested fanout locks or encoder waits. Keep the overall active
		// count stable even on a single-slot, on-demand source.
		f.removeQueueLocked(&f.units, queue, reader)
		sub := f.reserveLocked(ctx, &f.ps)
		f.activateQueueLocked(&f.ps, sub.queue)
		return sub, true
	}
	return Subscriber{}, false
}

func (f *Fanout) reserve(ctx context.Context, b *branch) (Subscriber, bool) {
	if f.HasViewerFactory() {
		return Subscriber{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.atCapacityLocked() {
		return Subscriber{}, false
	}
	return f.reserveLocked(ctx, b), true
}

func (f *Fanout) reserveLocked(ctx context.Context, b *branch) Subscriber {
	if b.subscribers == nil {
		b.subscribers = make(map[chan PSFrame]*queueObservation)
		b.history = make([]queueMark, f.limits.QueueSize)
	}
	queue := make(chan PSFrame, f.limits.QueueSize)
	observation := new(queueObservation)
	observation.live.Store(&liveQueue{fanout: f, branch: b, frames: queue})
	b.subscribers[queue] = observation
	start := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if observation.live.Load() != nil && !observation.active {
			f.startLocked(b, observation)
		}
	}
	stop := sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if observation.live.Load() == nil {
			return // already handed off to a direct reader
		}
		f.removeQueueLocked(b, queue, observation)
		if observation.active && f.active.Add(-1) == 0 {
			f.notify()
		}
	})
	detach := context.AfterFunc(ctx, stop)
	return Subscriber{C: queue, Start: start, Stop: func() { detach(); stop() }, fanout: f, queue: observation}
}

func (f *Fanout) removeQueueLocked(b *branch, queue chan PSFrame, observation *queueObservation) {
	if observation.active {
		b.active.Add(-1)
	}
	delete(b.subscribers, queue)
	drain(queue)
	close(queue)
	observation.rendition = nil
	observation.live.Store(nil)
	f.endDelivery(observation)
	if len(b.subscribers) == 0 {
		// A dormant rendition keeps its cumulative counters, not the
		// peak-sized subscriber map or the queue timing ring.
		b.subscribers = nil
		b.history = nil
		b.next, b.total = 0, 0
	}
}

func (f *Fanout) activateQueueLocked(b *branch, observation *queueObservation) {
	observation.active = true
	b.active.Add(1)
	f.keyframeEpoch.Add(1)
}

func (f *Fanout) startLocked(b *branch, observation *queueObservation) {
	f.activateQueueLocked(b, observation)
	if f.active.Add(1) == 1 {
		f.notify()
	}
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
	oversized := f.limits.QueueBytes > 0 && size >= f.limits.QueueBytes
	if oversized {
		f.oversized.Add(1)
		if size > f.limits.QueueBytes && !unit.lossRequiresRecovery() {
			// This packet cannot fit even an empty queue. Drop it across the
			// entire branch before advancing history: each nonempty queue is
			// a suffix of that ring, including its pending video pictures.
			for _, observation := range b.subscribers {
				if !observation.active {
					continue
				}
				f.overflows.Add(1)
				observation.stats.recordOverflow(byteLimit)
				observation.stats.DroppedFrames++
				b.stats.recordOverflow(byteLimit)
				b.stats.DroppedFrames++
			}
			return
		}
	}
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
	protectedRandomAccess := oversized && unit.Random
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

// AcquireGeneration pins a rendition just for the final in-memory publication
// of derived media. Never hold it over encoder I/O or a network write. Ordinary
// subscribers and the upstream publisher do not take this lock.
func (f *Fanout) AcquireGeneration(generation uint32) bool {
	f.generationMu.RLock()
	if f.Generation() == generation {
		return true
	}
	f.generationMu.RUnlock()
	return false
}

func (f *Fanout) ReleaseGeneration() { f.generationMu.RUnlock() }

type generationLink struct {
	invalidate func()
}

// LinkGeneration invalidates a dependent encoder and its already queued output
// during a Flush. The caller unlinks after its last publication, before using
// that output for another encoder. A racing unlink joins a pending invalidation.
func (f *Fanout) LinkGeneration(generation uint32, output *Fanout, cancel context.CancelFunc) (unlink func(), ok bool) {
	f.generationMu.Lock()
	defer f.generationMu.Unlock()
	if f == output || output == nil || cancel == nil || f.Generation() != generation {
		return nil, false
	}
	link := &generationLink{invalidate: sync.OnceFunc(func() {
		cancel()
		output.Flush()
	})}
	if f.derived == nil {
		f.derived = make(map[*generationLink]struct{})
	}
	f.derived[link] = struct{}{}
	return sync.OnceFunc(func() {
		f.generationMu.Lock()
		_, active := f.derived[link]
		delete(f.derived, link)
		if len(f.derived) == 0 {
			f.derived = nil
		}
		f.generationMu.Unlock()
		if !active {
			link.invalidate()
		}
	}), true
}

func (f *Fanout) Flush() {
	f.generationMu.Lock()
	f.mu.Lock()
	f.generation.Add(1)
	for _, b := range []*branch{&f.ps, &f.units} {
		for queue, observation := range b.subscribers {
			drain(queue)
			observation.recovery = true
		}
	}
	f.mu.Unlock()
	links := f.derived
	f.derived = nil
	f.generationMu.Unlock()
	// Propagation must never call into a dependent fanout with either lock
	// held. Its worker may be exiting and detaching its subscription.
	for link := range links {
		link.invalidate()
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
