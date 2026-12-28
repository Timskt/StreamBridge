package media

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestQueueStatsBranchLimitsAndRetirement(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 3, QueueBytes: 8})
	slow, fast := f.Subscribe(t.Context()), f.Subscribe(t.Context())
	reserved, ok := f.Reserve(t.Context())
	if !ok {
		t.Fatal("reserve pending TCP session")
	}
	defer reserved.Stop()
	defer fast.Stop()
	monitor := slow.QueueMonitor()
	publish := func(size int, key bool, codec Codec) {
		t.Helper()
		if err := f.Publish(PSFrame{Payload: make([]byte, size), Random: key, Codec: codec}); err != nil {
			t.Fatal(err)
		}
		(<-fast.C).Release()
	}
	publish(10, true, CodecH264)
	publish(3, false, CodecG711A)
	publish(5, false, CodecH264)
	if q := monitor.QueueStats(); q.QueuedFrames != 3 || q.PeakFrames != 3 || q.PeakBytes != 18 || q.OversizedUnits != 0 {
		t.Fatalf("protected random access frame missing from peak: %+v", q)
	}
	publish(6, false, CodecH264) // frame limit, two video and one audio lost
	publish(4, true, CodecH264)  // byte limit, one video lost
	want := QueueStats{QueuedFrames: 1, PeakFrames: 3, PeakBytes: 18, Overflows: 2, FrameOverflows: 1,
		ByteOverflows: 1, DroppedFrames: 4, DroppedVideo: 3, RecoveryEvents: 2}
	if got := monitor.QueueStats(); got != want || f.PSQueueStats() != want {
		t.Fatalf("slow=%+v branch=%+v want=%+v", got, f.PSQueueStats(), want)
	}
	if fast.QueueStats().Overflows != 0 || reserved.QueueStats() != (QueueStats{}) || f.AUQueueStats() != (QueueStats{}) {
		t.Fatal("overflow crossed subscriber or branch boundaries")
	}
	f.Flush()
	want.QueuedFrames = 0
	if got := monitor.QueueStats(); got != want {
		t.Fatalf("flush changed loss counts: %+v", got)
	}
	publish(3, true, CodecH264)
	slow.Stop()
	if got := monitor.QueueStats(); monitor.state.live.Load() != nil || got != want || f.PSQueueStats() != want {
		t.Fatalf("retirement retained media or discarded counters: %+v", got)
	}
}

func TestQueueStatsAgeAndConsumerExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewLimitedFanout(Limits{QueueSize: 4, MaxAge: time.Second})
		sub := f.Subscribe(t.Context())
		defer sub.Stop()
		video := PSFrame{Codec: CodecH264, Marker: true, Payload: []byte{1}}
		f.Publish(PSFrame{Codec: CodecG711U, Payload: []byte{2}})
		time.Sleep(time.Second)
		f.Publish(video)
		if frame := <-sub.C; frame.Discontinuity || frame.RecoveryRequired {
			t.Fatal("expired audio caused a video discontinuity")
		}
		f.Publish(video)
		time.Sleep(time.Second)
		recovered := false
		go func() {
			for frame := range sub.Frames(t.Context()) {
				recovered = frame.RecoveryRequired && frame.Discontinuity
				break
			}
		}()
		synctest.Wait()
		f.Publish(video)
		synctest.Wait()
		want := QueueStats{PeakFrames: 1, PeakBytes: 1, Overflows: 1, AgeOverflows: 1, ExpiredFrames: 1,
			DroppedFrames: 2, DroppedVideo: 1, RecoveryEvents: 1}
		if got := sub.QueueStats(); !recovered || got != want || f.PSQueueStats() != want {
			t.Fatalf("unexpected queue expiry: recovered=%v stats=%+v", recovered, got)
		}
	})
}

func TestQueueStatsAccessUnitRejectionsAndDirectReaders(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 3, QueueBytes: 8, MaxAge: time.Second})
	sub, ok := f.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	other, ok := f.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("second subscriber")
	}
	defer other.Stop()
	audio := AccessUnit{Codec: CodecG711A, Payload: []byte{1}, Received: time.Now().Add(-2 * time.Second)}
	f.PublishUnit(audio)
	var gate UnitGate
	gate.ready = true
	frame := <-sub.C
	if gate.Accept(sub, frame) || !gate.ready {
		t.Fatal("expired G.711 admitted or video gate reset")
	}
	frame.Release()
	(<-other.C).Release()
	f.PublishUnit(AccessUnit{Codec: CodecH265, Payload: make([]byte, 9)})
	if got := sub.QueueStats(); got.ExpiredFrames != 1 || got.DroppedFrames != 2 || got.ByteOverflows != 1 || got.DroppedVideo != 1 {
		t.Fatalf("lost direct reader or over-budget discard: %+v", got)
	}
	f.PublishUnit(AccessUnit{Codec: CodecH265, Payload: []byte{2}, Random: true})
	tooLarge := make([]byte, MaxAccessUnitSize+1)
	for _, codec := range []Codec{CodecG711A, CodecH265} {
		if err := f.PublishUnit(AccessUnit{Codec: codec, Payload: tooLarge}); !errors.Is(err, ErrAccessUnitTooLarge) {
			t.Fatal(err)
		}
		if codec == CodecG711A && f.AUQueueStats().QueuedFrames != 2 {
			t.Fatal("rejecting oversized audio flushed pending video")
		}
	}
	want := QueueStats{PeakFrames: 1, PeakBytes: 1, Overflows: 2, ByteOverflows: 2, OversizedUnits: 2,
		ExpiredFrames: 1, DroppedFrames: 9, DroppedVideo: 6, RecoveryEvents: 4}
	if got := f.AUQueueStats(); got != want || f.PSQueueStats() != (QueueStats{}) || f.Overflows() != 4 || f.RejectedOversizedUnits() != 2 {
		t.Fatalf("invalid AU totals: got=%+v want=%+v", got, want)
	}
	if got := sub.QueueStats(); got.OversizedUnits != 2 || got.DroppedFrames != 5 || got.DroppedVideo != 3 {
		t.Fatalf("invalid subscriber AU totals: %+v", got)
	}
}

func TestQueueMonitorConcurrentStop(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 2, MaxAge: time.Second})
	for range 32 {
		sub := f.Subscribe(t.Context())
		monitor := sub.QueueMonitor()
		f.Publish(PSFrame{Codec: CodecH264, deadline: time.Now().Add(-time.Second)})
		frame := <-sub.C
		var workers sync.WaitGroup
		workers.Go(func() { sub.Expired(frame) })
		workers.Go(func() {
			for range 32 {
				f.Publish(PSFrame{Codec: CodecH264})
				monitor.QueueStats()
			}
		})
		workers.Go(sub.Stop)
		workers.Wait()
		frame.Release()
		if q := monitor.QueueStats(); q.QueuedFrames != 0 || q.ExpiredFrames > 1 || monitor.state.live.Load() != nil || f.Active() || f.ps.history != nil || f.ps.subscribers != nil {
			t.Fatalf("queue retained after stop: %+v", q)
		}
	}
}
