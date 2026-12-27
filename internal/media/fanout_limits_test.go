package media

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestQueueLimitsIsolateSlowOutput(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 5, QueueBytes: 8})
	slow, fast := f.Subscribe(t.Context()), f.Subscribe(t.Context())
	defer slow.Stop()
	defer fast.Stop()
	publish := func(size int, random bool) {
		frame := PSFrame{Payload: make([]byte, size), Random: random}
		f.Publish(frame)
		if got := <-fast.C; got.Discontinuity || &got.Payload[0] != &frame.Payload[0] {
			t.Fatal("unblocked output must receive original shared payload")
		}
	}
	for range 8 {
		publish(3, false)
		<-slow.C
	}
	publish(10, true)
	publish(3, false)
	publish(5, false)
	if len(slow.C) != 3 || f.Overflows() != 0 || f.OversizedFrames() != 1 {
		t.Fatal("large keyframe or following budget lost")
	}
	publish(1, false)
	if got := <-slow.C; !got.Discontinuity || !got.RecoveryRequired || len(got.Payload) != 1 || f.Overflows() != 1 {
		t.Fatal("byte budget did not trigger recovery")
	}
	publish(4, false)
	publish(5, false)
	if f.Overflows() != 2 || len(slow.C) != 1 {
		t.Fatal("ordinary frame budget not enforced")
	}
}

func TestQueueKeepsBudgetSizedRandomAccessFrameWhileFollowingBudgetIsAvailable(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, QueueBytes: 8})
	slow, fast := f.Subscribe(t.Context()), f.Subscribe(t.Context())
	defer slow.Stop()
	defer fast.Stop()

	keyframe := PSFrame{Payload: make([]byte, 8), Random: true}
	f.Publish(keyframe)
	<-fast.C
	following := PSFrame{Payload: make([]byte, 3)}
	f.Publish(following)
	<-fast.C
	if got := f.Overflows(); got != 0 {
		t.Fatalf("a budget-sized keyframe was evicted before its following budget: overflows=%d", got)
	}
	if got := f.OversizedFrames(); got != 1 {
		t.Fatalf("budget-sized random access frame count=%d, want 1", got)
	}
	if len(slow.C) != 2 {
		t.Fatalf("queue retained %d frames, want keyframe and one following frame", len(slow.C))
	}

	next := PSFrame{Payload: make([]byte, 6)}
	f.Publish(next)
	<-fast.C
	if got := <-slow.C; len(got.Payload) != 6 || !got.Discontinuity || !got.RecoveryRequired {
		t.Fatal("the next overflow did not isolate the slow subscriber and request recovery")
	}
}

func TestOversizedPredictiveFrameDoesNotGetRandomAccessBudget(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, QueueBytes: 8})
	slow, fast := f.Subscribe(t.Context()), f.Subscribe(t.Context())
	defer slow.Stop()
	defer fast.Stop()

	f.Publish(PSFrame{Payload: make([]byte, 10)})
	f.Publish(PSFrame{Payload: []byte{1}})
	(<-fast.C).Release()

	if f.Overflows() != 2 || f.OversizedFrames() != 1 || len(slow.C) != 1 {
		t.Fatalf("oversized predictive frame bypassed the queue budget: overflows=%d oversized=%d queued=%d", f.Overflows(), f.OversizedFrames(), len(slow.C))
	}
	if frame := <-slow.C; !frame.Discontinuity || !frame.RecoveryRequired || len(frame.Payload) != 1 {
		t.Fatal("queue did not discard the oversized predictive frame and mark recovery")
	}
}

func TestQueueRetainsAtMostOneBudgetSizedRandomAccessFrame(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, QueueBytes: 8})
	slow, fast := f.Subscribe(t.Context()), f.Subscribe(t.Context())
	defer slow.Stop()
	defer fast.Stop()

	f.Publish(PSFrame{Payload: make([]byte, 10), Random: true})
	(<-fast.C).Release()
	f.Publish(PSFrame{Payload: make([]byte, 8), Random: true})
	(<-fast.C).Release()
	if f.Overflows() != 1 || f.OversizedFrames() != 2 || len(slow.C) != 1 {
		t.Fatalf("queue retained multiple budget-sized random-access frames: overflows=%d oversized=%d queued=%d", f.Overflows(), f.OversizedFrames(), len(slow.C))
	}
	if frame := <-slow.C; !frame.Random || !frame.Discontinuity || !frame.RecoveryRequired || len(frame.Payload) != 8 {
		t.Fatal("newest random-access frame did not replace the previous oversized frame")
	}
}

func TestQueueAgeEvictsOldFrames(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, MaxAge: time.Millisecond})
	sub := f.Subscribe(t.Context())
	defer sub.Stop()
	f.Publish(PSFrame{})
	frame := <-sub.C
	f.Publish(PSFrame{})
	time.Sleep(3 * time.Millisecond)
	if !frame.Expired() || (PSFrame{}).Expired() {
		t.Fatal("unexpected frame lifetime")
	}
	f.Publish(PSFrame{Random: true})
	if got := <-sub.C; !got.RecoveryRequired || !got.Random || f.Overflows() != 1 {
		t.Fatal("stale data remained queued")
	}
}

func TestAudioOnlyOverflowAndExpiryPreservePredictiveVideo(t *testing.T) {
	for _, audio := range []Codec{CodecG711A, CodecG711U} {
		t.Run(string(audio), func(t *testing.T) {
			f := NewFanout(1)
			sub := f.Subscribe(t.Context())
			defer sub.Stop()
			f.Publish(PSFrame{Codec: audio})
			f.Publish(PSFrame{Codec: CodecH264, Marker: true})
			if frame := <-sub.C; frame.Discontinuity || frame.RecoveryRequired || !frame.Marker {
				t.Fatal("losing only audio forced video recovery")
			}
			// If a missing video frame was already signalled by an audio
			// frame, preserve that signal even when more audio is evicted.
			f.Publish(PSFrame{Codec: CodecH264, Marker: true})
			f.Publish(PSFrame{Codec: audio})
			f.Publish(PSFrame{Codec: CodecH264, Marker: true})
			if frame := <-sub.C; !frame.Discontinuity || !frame.RecoveryRequired {
				t.Fatal("audio eviction erased a video loss")
			}
			queue := make(chan PSFrame, 2)
			queue <- PSFrame{Codec: audio, deadline: time.Now().Add(-time.Second)}
			queue <- PSFrame{Codec: CodecH264, Marker: true}
			close(queue)
			before := f.KeyframeEpoch()
			reader := Subscriber{C: queue, fanout: f}
			for frame := range reader.Frames(t.Context()) {
				if frame.Discontinuity || frame.RecoveryRequired || !frame.Marker || f.KeyframeEpoch() != before {
					t.Fatal("an expired G.711 packet forced video recovery")
				}
			}
		})
	}
}

func TestPendingSessionDoesNotBufferMedia(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, MaxSessions: 1})
	sub, ok := f.Reserve(t.Context())
	if !ok || f.Active() {
		t.Fatal("pending session counted as active")
	}
	if _, ok := f.Reserve(t.Context()); ok {
		t.Fatal("pending call did not consume capacity")
	}
	f.Publish(PSFrame{Random: true})
	if len(sub.C) != 0 {
		t.Fatal("pre-ACK keyframe was queued")
	}
	sub.Start()
	sub.Start()
	if !f.Active() {
		t.Fatal("output failed to start")
	}
	sub.Stop()
	sub.Start()
	if f.Active() {
		t.Fatal("closed session was reactivated")
	}
	for range 64 {
		ctx, cancel := context.WithCancel(t.Context())
		pending, ok := f.Reserve(ctx)
		if !ok {
			t.Fatal("capacity was not released")
		}
		var wg sync.WaitGroup
		wg.Go(pending.Start)
		wg.Go(cancel)
		wg.Go(func() { f.Publish(PSFrame{}) })
		pending.Stop()
		wg.Wait()
		if f.Active() {
			t.Fatal("request outlived cancellation")
		}
	}
}
