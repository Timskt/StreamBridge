package media

import (
	"math/bits"
	"sync/atomic"
)

// The idle budget is shared across all cameras, including after a reconnect.
// Two slots per power of two from 256 B to 512 KiB retain less than 2 MiB.
const (
	minPSBufferShift = 8
	maxPSBufferShift = 19
)

type psBufferPool [maxPSBufferShift - minPSBufferShift + 1]chan *psBuffer

type psBuffer struct {
	data []byte
	free chan *psBuffer
	refs atomic.Int32
}

var sharedPSBuffers = newPSBufferPool()

func newPSBufferPool() *psBufferPool {
	p := new(psBufferPool)
	for i := range p {
		p[i] = make(chan *psBuffer, 2)
	}
	return p
}

func (p *psBufferPool) acquire(size int) ([]byte, *psBuffer) {
	if p == nil || size > 1<<maxPSBufferShift {
		return make([]byte, 0, size), nil
	}
	shift := max(minPSBufferShift, bits.Len(uint(size-1)))
	free := p[shift-minPSBufferShift]
	var buf *psBuffer
	select {
	case buf = <-free:
	default:
		buf = &psBuffer{data: make([]byte, 0, 1<<shift), free: free}
	}
	buf.refs.Store(1) // producer, before Publish adds the active subscribers
	return buf.data[:0:size], buf
}

// Release returns one reference received directly from Subscriber.C. Copying
// a PSFrame does not create another reference. Frames handles this for loops.
func (f PSFrame) Release() {
	buf := f.buffer
	if buf == nil || buf.refs.Add(-1) != 0 {
		return
	}
	select {
	case buf.free <- buf:
	default: // a burst must neither block the writer nor grow the cache
	}
}
