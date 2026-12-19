package media

import (
	"context"
	"sync"
)

type Subscriber struct {
	C    <-chan PSFrame
	Stop func()
}

type Fanout struct {
	mu          sync.RWMutex
	subscribers map[uint64]*fanoutSubscriber
	nextID      uint64
	queueSize   int
}

type fanoutSubscriber struct {
	mu     sync.Mutex
	queue  chan PSFrame
	closed bool
}

func NewFanout(queueSize int) *Fanout {
	if queueSize < 1 {
		queueSize = 1
	}
	return &Fanout{subscribers: make(map[uint64]*fanoutSubscriber), queueSize: queueSize}
}

func (f *Fanout) Subscribe(ctx context.Context) Subscriber {
	ctx, cancel := context.WithCancel(ctx)
	f.mu.Lock()
	id := f.nextID
	f.nextID++
	sub := &fanoutSubscriber{queue: make(chan PSFrame, f.queueSize)}
	f.subscribers[id] = sub
	f.mu.Unlock()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			f.remove(id, sub)
		})
	}
	go func() {
		<-ctx.Done()
		stop()
	}()
	return Subscriber{C: sub.queue, Stop: stop}
}

func (f *Fanout) Publish(unit PSFrame) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	for _, sub := range f.subscribers {
		sub.mu.Lock()
		if sub.closed {
			sub.mu.Unlock()
			continue
		}
		frame := unit
		select {
		case sub.queue <- frame:
		default:
			// A slow output must not stop the source. Drop stale queued data and
			// make the consumer resynchronize at a random access frame.
			for {
				select {
				case <-sub.queue:
				default:
					frame.Discontinuity = true
					frame.RecoveryRequired = true
					sub.queue <- frame
					goto published
				}
			}
		published:
		}
		sub.mu.Unlock()
	}
}

func (f *Fanout) remove(id uint64, sub *fanoutSubscriber) {
	f.mu.Lock()
	delete(f.subscribers, id)
	f.mu.Unlock()
	sub.mu.Lock()
	if !sub.closed {
		sub.closed = true
		close(sub.queue)
	}
	sub.mu.Unlock()
}
