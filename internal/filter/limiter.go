package filter

import (
	"container/list"
	"sync"
)

// Limiter bounds concurrent rendition workers across sources. A slot includes
// waiting for an upstream keyframe and is held until the child is reaped.
// The zero value permits unlimited workers and still tracks usage.
type Limiter struct {
	mu      sync.Mutex
	max     int
	active  int
	waiting list.List
}

type LimitSnapshot struct {
	Max     int `json:"max"`
	Active  int `json:"active"`
	Waiting int `json:"waiting"`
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
	return LimitSnapshot{Max: l.max, Active: l.active, Waiting: l.waiting.Len()}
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
	if l.max == 0 || l.active < l.max {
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
			l.handoff()
		default:
			l.waiting.Remove(entry)
		}
	}
}

func (l *Limiter) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.handoff()
}

func (l *Limiter) handoff() {
	if next := l.waiting.Front(); next != nil {
		close(l.waiting.Remove(next).(chan struct{}))
		return
	}
	l.active--
}
