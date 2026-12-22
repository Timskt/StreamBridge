package filter

import (
	"container/list"
	"sync"
)

// Limiter bounds concurrent rendition workers across sources. A slot includes
// waiting for an upstream keyframe and is held until the child is reaped.
// The zero value permits unlimited workers and still tracks usage.
type Limiter struct {
	mu         sync.Mutex
	max        int
	active     int
	waiting    list.List
	cpuBusy    bool
	cpuPercent int
}

type LimitSnapshot struct {
	Max        int  `json:"max"`
	Active     int  `json:"active"`
	Waiting    int  `json:"waiting"`
	CPUBusy    bool `json:"cpu_busy,omitempty"`
	CPUPercent int  `json:"cpu_percent,omitempty"`
}

func NewLimiter(max int) *Limiter {
	if max < 0 {
		max = 0
	}
	return &Limiter{max: max}
}

func (l *Limiter) Snapshot() LimitSnapshot {
	if l == nil {
		return LimitSnapshot{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return LimitSnapshot{
		Max: l.max, Active: l.active, Waiting: l.waiting.Len(),
		CPUBusy: l.cpuBusy, CPUPercent: l.cpuPercent,
	}
}

// ShouldYield lets a worker retain its existing slot during source recovery
// or a scene change if the waiting worker cannot be admitted due to load.
func (l *Limiter) ShouldYield() bool {
	status := l.Snapshot()
	return status.Waiting > 0 && !status.CPUBusy
}

func (l *Limiter) available() bool {
	return !l.cpuBusy && (l.max == 0 || l.active < l.max)
}

// reserve returns a nil channel for immediate admission. Otherwise the
// controller selects on the grant alongside cancellation and viewer changes.
// Calling release once removes either the pending request or the owned slot.
func (l *Limiter) reserve() (<-chan struct{}, func()) {
	if l == nil {
		return nil, func() {}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.available() {
		l.active++
		return nil, l.release
	}
	ready := make(chan struct{})
	entry := l.waiting.PushBack(ready)
	return ready, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		select {
		case <-ready:
			// Cancellation may race with a handoff. In that case the slot
			// already belongs to us and must pass to the next waiter.
			l.active--
			l.admitWaiting()
		default:
			l.waiting.Remove(entry)
		}
	}
}

func (l *Limiter) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active--
	l.admitWaiting()
}

// Called with mu held. Several slots may have become free during a pause.
func (l *Limiter) admitWaiting() {
	for l.waiting.Len() > 0 && l.available() {
		next := l.waiting.Front()
		l.active++
		close(l.waiting.Remove(next).(chan struct{}))
	}
}
