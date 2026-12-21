package media

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"time"
)

type Subscriber struct {
	// Direct readers must Release each received frame. Prefer Frames.
	C      <-chan PSFrame
	Start  func()
	Stop   func()
	fanout *Fanout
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
				if frame.Expired() {
					frame.Release()
					expired = true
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
}

type Fanout struct {
	mu            sync.Mutex
	limits        Limits
	subscribers   map[chan PSFrame]bool // false reserves capacity while waiting for TCP ACK
	active        atomic.Int32
	keyframeEpoch atomic.Uint64
	changed       chan struct{}
	overflows     atomic.Uint64
	oversized     atomic.Uint64

	// Every non-empty queue contains a suffix of the same published frames.
	// Track byte offsets once per input, independent of the subscriber count.
	history []queueMark
	next    int
	total   uint64
}

type queueMark struct {
	start    uint64
	deadline time.Time
}

func NewFanout(queueSize int) *Fanout {
	return NewLimitedFanout(Limits{QueueSize: queueSize})
}

func NewLimitedFanout(limits Limits) *Fanout {
	limits.QueueSize = max(1, limits.QueueSize)
	f := &Fanout{limits: limits, subscribers: make(map[chan PSFrame]bool), changed: make(chan struct{}, 1)}
	if limits.QueueBytes > 0 || limits.MaxAge > 0 {
		f.history = make([]queueMark, limits.QueueSize)
	}
	return f
}

func (f *Fanout) Active() bool             { return f.active.Load() > 0 }
func (f *Fanout) KeyframeEpoch() uint64    { return f.keyframeEpoch.Load() }
func (f *Fanout) Changes() <-chan struct{} { return f.changed }
func (f *Fanout) Overflows() uint64        { return f.overflows.Load() }
func (f *Fanout) OversizedFrames() uint64  { return f.oversized.Load() }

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
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limits.MaxSessions > 0 && len(f.subscribers) >= f.limits.MaxSessions {
		return Subscriber{}, false
	}
	queue := make(chan PSFrame, f.limits.QueueSize)
	f.subscribers[queue] = false
	start := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if active, exists := f.subscribers[queue]; exists && !active {
			f.subscribers[queue] = true
			f.keyframeEpoch.Add(1)
			if f.active.Add(1) == 1 {
				f.notify()
			}
		}
	}
	stop := sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.subscribers[queue] && f.active.Add(-1) == 0 {
			f.notify()
		}
		delete(f.subscribers, queue)
		drain(queue)
		close(queue)
	})
	detach := context.AfterFunc(ctx, stop)
	return Subscriber{C: queue, Start: start, Stop: func() { detach(); stop() }, fanout: f}, true
}

func (f *Fanout) Publish(unit PSFrame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Establish every queued reference before any consumer can release it.
	// Start and Stop also hold mu, so active excludes pending TCP calls.
	if unit.buffer != nil {
		unit.buffer.refs.Add(f.active.Load())
	}
	var now time.Time
	if f.limits.MaxAge > 0 {
		now = time.Now()
		unit.deadline = now.Add(f.limits.MaxAge)
	}
	if f.limits.QueueBytes > 0 && len(unit.Payload) > f.limits.QueueBytes {
		f.oversized.Add(1)
	}
	for queue, active := range f.subscribers {
		if !active {
			continue
		}
		frame := unit
		if f.full(len(queue), len(frame.Payload), now) {
			// Only this goroutine produces while the lock is held. A consumer
			// may drain concurrently, so each receive must be non-blocking.
			drain(queue)
			frame.Discontinuity = true
			frame.RecoveryRequired = true
			f.overflows.Add(1)
		}
		queue <- frame
	}
	if len(f.history) != 0 {
		f.history[f.next] = queueMark{start: f.total, deadline: unit.deadline}
		f.next = (f.next + 1) % len(f.history)
		f.total += uint64(len(unit.Payload))
	}
}

func drain(queue chan PSFrame) {
	for {
		select {
		case frame, ok := <-queue:
			if !ok {
				return
			}
			frame.Release()
		default:
			return
		}
	}
}

func (f *Fanout) full(count, incoming int, now time.Time) bool {
	if count == f.limits.QueueSize {
		return true
	}
	if count == 0 || len(f.history) == 0 {
		return false
	}
	oldest := (f.next + len(f.history) - count) % len(f.history)
	mark := f.history[oldest]
	if !mark.deadline.IsZero() && !now.Before(mark.deadline) {
		return true
	}
	budget := uint64(f.limits.QueueBytes)
	if budget == 0 {
		return false
	}
	queued := f.total - mark.start
	// A single oversize access unit (usually an IDR) is always admissible.
	// Give the frames behind it their regular budget so they don't immediately
	// evict the only picture from which decoding can restart.
	if queued > budget {
		queued = 0
		if count > 1 {
			queued = f.total - f.history[(oldest+1)%len(f.history)].start
		}
	}
	return queued+uint64(incoming) > budget
}

func (p PSFrame) Expired() bool {
	return !p.deadline.IsZero() && !time.Now().Before(p.deadline)
}
