package media

import (
	"math/bits"
	"sync/atomic"
)

const (
	minPSBufferShift = 8
	maxPSBufferShift = 19
)

type psBufferPool [maxPSBufferShift - minPSBufferShift + 1]chan *psBuffer

type psBuffer struct {
	data []byte
	free chan *psBuffer
	refs atomic.Int32
	unit AccessUnit
}

var sharedPSBuffers = newPSBufferPool()
var sharedAccessUnitBuffers = make(chan *psBuffer, 256)

// The AU metadata pool shares one wrapper across a frame's subscriber queues.
// Payload slices stay read-only and the wrapper clears them on its last release.
func acquireAccessUnitBuffer(unit AccessUnit) *psBuffer {
	var buffer *psBuffer
	select {
	case buffer = <-sharedAccessUnitBuffers:
	default:
		buffer = &psBuffer{free: sharedAccessUnitBuffers}
	}
	buffer.unit = unit
	buffer.refs.Store(1) // publisher reference before per-subscriber references
	return buffer
}

func newPSBufferPool() *psBufferPool {
	p := new(psBufferPool)
	// One idle budget shared across all cameras, including reconnects.
	// Favor batches of small audio and predictive pictures over retaining
	// a second 512 KiB keyframe. Maximum idle payload is 1,924 KiB.
	slots := [len(psBufferPool{})]int{16, 16, 8, 8, 8, 8, 8, 4, 4, 2, 2, 1}
	for i, n := range slots {
		p[i] = make(chan *psBuffer, n)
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

// Release returns one PS payload or AU metadata reference received directly
// from Subscriber.C. Copying a PSFrame does not create another reference.
// Frames handles this for loops.
func (f PSFrame) Release() {
	buf := f.buffer
	if buf == nil || buf.refs.Add(-1) != 0 {
		return
	}
	buf.unit = AccessUnit{}
	select {
	case buf.free <- buf:
	default: // a burst must neither block the writer nor grow the cache
	}
}
