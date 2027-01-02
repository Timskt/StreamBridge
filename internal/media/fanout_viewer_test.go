package media

import (
	"context"
	"testing"
	"time"
)

func TestViewerFramesDrainAndRelease(t *testing.T) {
	for _, stop := range []string{"eof", "consumer", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			pool := newPSBufferPool()
			f := NewFanout(4)
			done := make(chan struct{})
			f.SetViewerDone(done)
			sub := f.Subscribe(t.Context())
			defer sub.Stop()
			var buffers [3]*psBuffer
			for i := range buffers {
				data, buf := pool.acquire(200)
				buffers[i] = buf
				frame := PSFrame{Payload: data[:200], buffer: buf}
				f.Publish(frame)
				frame.Release()
			}
			close(done)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if stop == "cancel" {
				cancel()
			}
			n := 0
			for frame := range sub.Frames(ctx) {
				if frame.buffer != buffers[n] || frame.buffer.refs.Load() != 1 {
					t.Fatal("viewer lost a frame or released its payload during delivery")
				}
				n++
				if stop == "consumer" {
					break
				}
			}
			if n != map[string]int{"eof": 3, "consumer": 1, "cancel": 0}[stop] || ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("delivered %d frames, ctx error %v", n, ctx.Err())
			}
			sub.Stop()
			for _, buf := range buffers {
				if buf.refs.Load() != 0 {
					t.Fatal("viewer retained pooled payload after exit")
				}
			}
		})
	}
}

func TestViewerDrainHonorsRecovery(t *testing.T) {
	f := NewFanout(2)
	done := make(chan struct{})
	f.SetViewerDone(done)
	queue := make(chan PSFrame, 2)
	queue <- PSFrame{deadline: time.Now().Add(-time.Second)}
	queue <- PSFrame{Random: true}
	close(done)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	sub := Subscriber{C: queue, fanout: f}
	count := 0
	for frame := range sub.Frames(ctx) {
		if !frame.Random || !frame.RecoveryRequired || !frame.Discontinuity {
			t.Fatal("EOF drain bypassed queue age or recovery checks")
		}
		count++
	}
	if count != 1 || ctx.Err() != nil {
		t.Fatalf("EOF drain returned %d fresh frames, ctx error %v", count, ctx.Err())
	}
}
