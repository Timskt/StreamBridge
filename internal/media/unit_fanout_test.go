package media

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestUnitAndPSSubscribersHaveIndependentBranches(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, MaxSessions: 2})
	units, ok := f.SubscribeUnits(context.Background())
	if !ok {
		t.Fatal("could not subscribe to codec access units")
	}
	ps := f.Subscribe(context.Background())
	defer units.Stop()
	defer ps.Stop()
	unit := AccessUnit{Codec: CodecH265, NALUs: [][]byte{{0x26, 1, 2}}, PTS90k: 123456, Random: true}
	f.PublishUnit(unit)
	frame := <-units.C
	if frame.Unit == nil || frame.Unit.Codec != CodecH265 || frame.Unit.PTS90k != unit.PTS90k || !frame.Random {
		t.Fatal("lost codec metadata")
	}
	frame.Release()
	if len(ps.C) != 0 {
		t.Fatal("unit branch leaked into the PS branch")
	}
	if pts, ok := f.LastPTS(); !ok || pts != unit.PTS90k {
		t.Fatal("unit-only publication lost its full timestamp")
	}
	f.Publish(PSFrame{Codec: CodecH264, Payload: []byte{1, 2, 3}, Timestamp90k: 7})
	if got := <-ps.C; len(got.Payload) != 3 {
		t.Fatal("PS branch lost its payload")
	}
	if len(units.C) != 0 {
		t.Fatal("PS branch leaked into the unit branch")
	}
	if !f.Active() || !f.PSActive() || !f.UnitsActive() {
		t.Fatal("active branch counts are wrong")
	}
}

func TestReserveUnitsStartsOnlyCodecBranch(t *testing.T) {
	f := NewFanout(4)
	sub, ok := f.ReserveUnits(context.Background())
	if !ok {
		t.Fatal("could not reserve codec access unit subscriber")
	}
	defer sub.Stop()
	if f.UnitsActive() || f.PSActive() {
		t.Fatal("reservation started a media branch before activation")
	}
	sub.Start()
	if !f.UnitsActive() || f.PSActive() {
		t.Fatal("reservation activated the wrong media branch")
	}
	f.PublishUnit(AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1}}})
	frame := <-sub.C
	if frame.Unit == nil || !frame.Random {
		t.Fatal("reserved codec branch did not receive its access unit")
	}
	frame.Release()
}

func TestInactiveUnitFanoutStillTracksLatestVideoPTS(t *testing.T) {
	fanout := NewFanout(2)
	fanout.PublishUnit(AccessUnit{Codec: CodecH264, PTS90k: 900_000})
	if pts, ok := fanout.LastPTS(); !ok || pts != 900_000 {
		t.Fatal("inactive unit branch stopped tracking the published source PTS")
	}
}

func TestSharedAccessUnitMetadataLivesUntilTheSlowestReaderReleasesIt(t *testing.T) {
	fanout := NewFanout(2)
	fast, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe fast reader")
	}
	defer fast.Stop()
	slow, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe slow reader")
	}
	defer slow.Stop()

	unit := AccessUnit{Codec: CodecH264, Random: true, PTS90k: 90000, NALUs: [][]byte{{0x65, 1, 2}}}
	fanout.PublishUnit(unit)
	fastFrame := <-fast.C
	slowFrame := <-slow.C
	fastFrame.Release()
	secondUnit := AccessUnit{Codec: CodecH264, PTS90k: 99000, NALUs: [][]byte{{0x41, 3, 4}}}
	fanout.PublishUnit(secondUnit)
	(<-fast.C).Release()
	if slowFrame.Unit.PTS90k != unit.PTS90k || !bytes.Equal(slowFrame.Unit.NALUs[0], unit.NALUs[0]) {
		t.Fatal("fast-reader release invalidated the slow reader's shared AU metadata")
	}
	slowFrame.Release()
	last := <-slow.C
	defer last.Release()
	if last.Unit.PTS90k != secondUnit.PTS90k || !bytes.Equal(last.Unit.NALUs[0], secondUnit.NALUs[0]) {
		t.Fatal("shared AU metadata was reused before the slow reader finished")
	}
}

func TestRepeatedAccessUnitSubscriberCancellationReturnsMetadata(t *testing.T) {
	fanout := NewFanout(4)
	unit := AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1, 2}}}

	warm, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe warm-up reader")
	}
	fanout.PublishUnit(unit)
	(<-warm.C).Release()
	warm.Stop()
	baseline := len(sharedAccessUnitBuffers)

	for round := range 500 {
		ctx, cancel := context.WithCancel(t.Context())
		slow, ok := fanout.SubscribeUnits(ctx)
		if !ok {
			cancel()
			t.Fatal("failed to subscribe reader during cancellation loop")
		}
		fast, ok := fanout.SubscribeUnits(t.Context())
		if !ok {
			slow.Stop()
			cancel()
			t.Fatal("failed to subscribe fast reader during cancellation loop")
		}
		fanout.PublishUnit(unit)
		(<-fast.C).Release()
		fast.Stop()
		cancel()
		slow.Stop()
		if got := len(sharedAccessUnitBuffers); got != baseline {
			t.Fatalf("AU metadata refs were not returned after cancellation round %d: got %d pooled, want %d", round+1, got, baseline)
		}
	}
	if fanout.Active() {
		t.Fatal("unit subscribers remained active after the cancellation loop")
	}
}

func TestBoundedAccessUnitFanoutDoesNotAllocatePerFrame(t *testing.T) {
	fanout := NewLimitedFanout(Limits{QueueSize: 64, QueueBytes: 2048 << 10, MaxAge: 500 * time.Millisecond})
	first, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe first reader")
	}
	defer first.Stop()
	second, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe second reader")
	}
	defer second.Stop()
	unit := AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1}}, Received: time.Now().Add(time.Hour)}

	allocations := testing.AllocsPerRun(1000, func() {
		fanout.PublishUnit(unit)
		(<-first.C).Release()
		(<-second.C).Release()
	})
	if allocations != 0 {
		t.Fatalf("bounded access-unit fanout allocates per frame: %f allocs/op", allocations)
	}
}

func TestAccessUnitQueuePreservesBudgetSizedRandomAccessFrame(t *testing.T) {
	fanout := NewLimitedFanout(Limits{QueueSize: 4, QueueBytes: 8})
	slow, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe slow reader")
	}
	fast, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe fast reader")
	}
	defer slow.Stop()
	defer fast.Stop()

	keyframe := AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0, 0, 0, 1}}}
	fanout.PublishUnit(keyframe)
	(<-fast.C).Release()
	fanout.PublishUnit(AccessUnit{Codec: CodecG711A, Payload: []byte{1, 2, 3}})
	(<-fast.C).Release()
	if got := fanout.Overflows(); got != 0 {
		t.Fatalf("a budget-sized AU keyframe was evicted before its following budget: overflows=%d", got)
	}
	if got := fanout.OversizedFrames(); got != 1 || len(slow.C) != 2 {
		t.Fatalf("access-unit queue lost its budget-sized keyframe: large=%d queued=%d", got, len(slow.C))
	}

	fanout.PublishUnit(AccessUnit{Codec: CodecG711A, Payload: []byte{1, 2, 3, 4, 5, 6}})
	(<-fast.C).Release()
	got := <-slow.C
	defer got.Release()
	if got.Unit == nil || !got.Discontinuity || !got.RecoveryRequired || len(got.Unit.Payload) != 6 {
		t.Fatal("the next AU overflow did not isolate the slow subscriber and request recovery")
	}
}

func TestAccessUnitQueueDoesNotProtectOversizedPredictiveFrame(t *testing.T) {
	fanout := NewLimitedFanout(Limits{QueueSize: 4, QueueBytes: 8})
	slow, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe slow reader")
	}
	fast, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		slow.Stop()
		t.Fatal("failed to subscribe fast reader")
	}
	defer slow.Stop()
	defer fast.Stop()

	if err := fanout.PublishUnit(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 1, 2, 3, 4, 5, 6, 7, 8, 9}}}); err != nil {
		t.Fatal(err)
	}
	fanout.PublishUnit(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 10}}})
	(<-fast.C).Release()

	if fanout.Overflows() != 2 || fanout.OversizedFrames() != 1 || len(slow.C) != 1 {
		t.Fatalf("oversized predictive AU bypassed the queue budget: overflows=%d oversized=%d queued=%d", fanout.Overflows(), fanout.OversizedFrames(), len(slow.C))
	}
	if frame := <-slow.C; !frame.Discontinuity || !frame.RecoveryRequired || frame.Unit.Random {
		t.Fatal("queue did not discard the oversized predictive AU and mark recovery")
	} else {
		frame.Release()
	}
}

func TestFanoutRejectsAccessUnitsAboveEightMiBAndRequestsRecovery(t *testing.T) {
	fanout := NewFanout(4)
	slow, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe slow reader")
	}
	fast, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		slow.Stop()
		t.Fatal("failed to subscribe fast reader")
	}
	defer slow.Stop()
	defer fast.Stop()

	fanout.PublishUnit(AccessUnit{Codec: CodecH264, Random: true, PTS90k: 90_000, NALUs: [][]byte{{0x65, 1}}})
	(<-fast.C).Release()
	epoch := fanout.KeyframeEpoch()
	large := make([]byte, MaxAccessUnitSize+1)
	large[0] = 0x41
	if err := fanout.PublishUnit(AccessUnit{Codec: CodecH264, PTS90k: 180_000, NALUs: [][]byte{large}}); !errors.Is(err, ErrAccessUnitTooLarge) {
		t.Fatalf("oversized access unit returned %v", err)
	}
	if fanout.RejectedOversizedUnits() != 1 || fanout.Overflows() != 2 || fanout.KeyframeEpoch() <= epoch {
		t.Fatal("oversized access unit was not counted or did not request recovery on active readers")
	}
	if pts, ok := fanout.LastPTS(); !ok || pts != 90_000 {
		t.Fatal("rejected access unit advanced the last published timestamp")
	}
	fanout.PublishUnit(AccessUnit{Codec: CodecH264, PTS90k: 270_000, NALUs: [][]byte{{0x41, 2}}})
	for _, subscriber := range []Subscriber{slow, fast} {
		frame := <-subscriber.C
		if !frame.Discontinuity || !frame.RecoveryRequired || frame.Unit.Random {
			frame.Release()
			t.Fatal("reader resumed without a visible recovery boundary")
		}
		frame.Release()
	}
}

func TestAccessUnitQueueRetainsAtMostOneBudgetSizedRandomAccessFrame(t *testing.T) {
	fanout := NewLimitedFanout(Limits{QueueSize: 4, QueueBytes: 8})
	slow, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("failed to subscribe slow reader")
	}
	fast, ok := fanout.SubscribeUnits(t.Context())
	if !ok {
		slow.Stop()
		t.Fatal("failed to subscribe fast reader")
	}
	defer slow.Stop()
	defer fast.Stop()

	fanout.PublishUnit(AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1, 2, 3, 4, 5}}})
	(<-fast.C).Release()
	fanout.PublishUnit(AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1, 2, 3}}})
	(<-fast.C).Release()
	if fanout.Overflows() != 1 || fanout.OversizedFrames() != 2 || len(slow.C) != 1 {
		t.Fatalf("AU queue retained multiple budget-sized random-access frames: overflows=%d oversized=%d queued=%d", fanout.Overflows(), fanout.OversizedFrames(), len(slow.C))
	}
	frame := <-slow.C
	if frame.Unit == nil || !frame.Unit.Random || !frame.Discontinuity || !frame.RecoveryRequired || frame.Unit.annexBSize() != 8 {
		if frame.Unit != nil {
			frame.Release()
		}
		t.Fatal("newest AU random-access frame did not replace the previous oversized frame")
	}
	frame.Release()
}

func TestFlushKeepsSubscribersActiveAndDiscardsQueues(t *testing.T) {
	f := NewFanout(4)
	sub := f.Subscribe(context.Background())
	f.Publish(PSFrame{Payload: []byte{1}})
	if len(sub.C) != 1 {
		t.Fatal("missing queued payload")
	}
	f.Flush()
	if len(sub.C) != 0 || !f.Active() {
		t.Fatal("flush changed active state or retained data")
	}
	f.Publish(PSFrame{Payload: []byte{2}, Random: true})
	frame := <-sub.C
	if !frame.Discontinuity || !frame.RecoveryRequired {
		t.Fatal("flush did not mark the next frame as a recovery boundary")
	}
	frame.Release()
	f.Publish(PSFrame{Payload: []byte{3}, Random: true})
	frame = <-sub.C
	if frame.Discontinuity || frame.RecoveryRequired {
		t.Fatal("flush recovery boundary was repeated")
	}
	frame.Release()
}

func BenchmarkBoundedAccessUnitFanout(b *testing.B) {
	fanout := NewLimitedFanout(Limits{QueueSize: 64, QueueBytes: 2048 << 10, MaxAge: 500 * time.Millisecond})
	first, ok := fanout.SubscribeUnits(b.Context())
	if !ok {
		b.Fatal("failed to subscribe first benchmark reader")
	}
	second, ok := fanout.SubscribeUnits(b.Context())
	if !ok {
		b.Fatal("failed to subscribe second benchmark reader")
	}
	defer first.Stop()
	defer second.Stop()
	unit := AccessUnit{
		Codec: CodecH264, Random: true,
		NALUs:    [][]byte{{0, 0, 0, 1, 0x65, 0x88}, {0, 0, 0, 1, 0x41, 0x9a}},
		Received: time.Now().Add(time.Hour),
	}
	b.ReportAllocs()
	for b.Loop() {
		fanout.PublishUnit(unit)
		(<-first.C).Release()
		(<-second.C).Release()
	}
}
