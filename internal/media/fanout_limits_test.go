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
