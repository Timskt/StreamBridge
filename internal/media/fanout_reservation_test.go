package media

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
)

func TestPSReservationSharesAdmissionAndAllocatesOnActivation(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 1024, MaxSessions: 2})
	first, ok := f.ReservePS(t.Context())
	if !ok || f.ps.history != nil || f.ps.subscribers != nil || f.Active() || f.KeyframeEpoch() != 0 {
		t.Fatal("reservation allocated or activated the PS queue")
	}
	publish := func() {
		t.Helper()
		if err := f.Publish(PSFrame{Marker: true, Random: true, Payload: []byte{1}}); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	units, ok := f.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("AU consumer could not use the remaining slot")
	}
	defer units.Stop()
	if unexpected, ok := f.Reserve(t.Context()); ok {
		unexpected.Stop()
		t.Fatal("PS subscription bypassed the shared limit")
	}
	if unexpected, ok := f.ReservePS(t.Context()); ok {
		unexpected.Release()
		t.Fatal("PS reservation bypassed the shared limit")
	}
	sub, ok := first.Activate()
	if !ok || cap(sub.C) != 1024 || len(sub.C) != 0 || !f.PSActive() || f.KeyframeEpoch() != 2 {
		t.Fatal("activation did not start a fresh queue in the reserved slot")
	}
	defer sub.Stop()
	first.Release()
	if unexpected, ok := first.Activate(); ok {
		unexpected.Stop()
		t.Fatal("reservation activated twice")
	}
	if unexpected, ok := f.ReserveUnits(t.Context()); ok {
		unexpected.Stop()
		t.Fatal("activation lost the reservation's slot")
	}
	publish()
	if stats := sub.QueueStats(); stats.QueuedFrames != 1 || stats.PeakBytes != 1 {
		t.Fatalf("active subscriber missed media or reported stale frames: %+v", stats)
	}
	sub.Stop()
	if f.ps.history != nil || f.ps.subscribers != nil || f.PSActive() || !f.UnitsActive() {
		t.Fatal("closing PS did not release its queue independently of AU")
	}
}

func TestPSReservationActivationReleaseAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewLimitedFanout(Limits{QueueSize: 1, MaxSessions: 1})
		for range 50 {
			ctx, cancel := context.WithCancel(t.Context())
			pending, ok := f.ReservePS(ctx)
			if !ok {
				cancel()
				t.Fatal("previous reservation retained capacity")
			}
			var workers sync.WaitGroup
			workers.Go(func() {
				if sub, ok := pending.Activate(); ok {
					sub.Stop()
				}
			})
			workers.Go(pending.Release)
			workers.Go(cancel)
			workers.Wait()
			synctest.Wait()
			if f.pendingPS != 0 || f.Active() || f.ps.subscribers != nil || f.ps.history != nil {
				t.Fatal("concurrent activation, release and cancellation retained resources")
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		pending, ok := f.ReservePS(ctx)
		if !ok {
			cancel()
			t.Fatal("previous reservation retained capacity")
		}
		cancel()
		synctest.Wait()
		if sub, ok := pending.Activate(); ok {
			sub.Stop()
			t.Fatal("activated a canceled reservation")
		}
		if pending, ok := f.ReservePS(ctx); ok {
			pending.Release()
			t.Fatal("reserved capacity with a canceled context")
		}
		if f.pendingPS != 0 {
			t.Fatal("cancellation did not release the slot")
		}
	})
}

func TestResumeDirectPSReclaimsOnlyTheLastRenditionReader(t *testing.T) {
	input := NewLimitedFanout(Limits{QueueSize: 2, MaxSessions: 2})
	output := NewFanout(2)
	first := output.Subscribe(t.Context())
	last := output.Subscribe(t.Context())
	other, ok := input.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("could not start independent AU reader")
	}
	defer other.Stop()
	encoder, ok := input.SubscribeRendition(t.Context(), output)
	if !ok {
		t.Fatal("could not subscribe filter")
	}
	defer encoder.Stop()
	if err := input.PublishUnit(AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1}}}); err != nil {
		t.Fatal(err)
	}
	first.Stop()
	if _, ok := input.ResumeDirectPS(t.Context(), first); ok {
		t.Fatal("stole a slot from a filter still serving another viewer")
	}
	last.Stop()
	unrelated := NewFanout(1).Subscribe(t.Context())
	unrelated.Stop()
	if _, ok := input.ResumeDirectPS(t.Context(), unrelated); ok {
		t.Fatal("stole a different rendition's slot")
	}
	if len(encoder.C) != 1 || input.KeyframeEpoch() != 2 {
		t.Fatal("declined switch changed the live queue")
	}
	raw, ok := input.ResumeDirectPS(t.Context(), last)
	if !ok || !input.PSActive() || !input.UnitsActive() || input.active.Load() != 2 || input.KeyframeEpoch() != 3 {
		t.Fatal("handoff did not preserve total demand or request a fresh keyframe")
	}
	defer raw.Stop()
	if _, open := <-encoder.C; open || encoder.QueueStats().QueuedFrames != 0 || encoder.queue.rendition != nil {
		t.Fatal("old filter retained a queued frame or a downstream reference")
	}
	encoder.Stop()
	encoder.Start()
	if _, ok := input.ReservePS(t.Context()); ok {
		t.Fatal("late encoder cleanup released the replacement's slot")
	}
	frame := <-other.C
	defer frame.Release()
	if frame.Unit == nil || frame.Unit.NALUs[0][1] != 1 || len(raw.C) != 0 {
		t.Fatal("reclaimed data crossed queues or invalidated another reader")
	}
	if err := input.Publish(PSFrame{Random: true, Marker: true, Timestamp90k: 9000}); err != nil {
		t.Fatal(err)
	}
	if got := <-raw.C; got.Timestamp90k != 9000 || !got.Random {
		t.Fatal("new direct subscriber missed the keyframe")
	}
}

func TestResumeDirectPSConcurrentEncoderTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		input := NewLimitedFanout(Limits{QueueSize: 1, MaxSessions: 1})
		output := NewFanout(1)
		for range 50 {
			ctx, cancel := context.WithCancel(t.Context())
			viewer := output.Subscribe(t.Context())
			encoder, ok := input.SubscribeRendition(ctx, output)
			if !ok {
				cancel()
				t.Fatal("could not start encoder")
			}
			viewer.Stop()
			var workers sync.WaitGroup
			workers.Go(encoder.Stop)
			workers.Go(cancel)
			reader, ok := input.ResumeDirectPS(t.Context(), viewer)
			workers.Wait()
			synctest.Wait()
			if !ok || !input.PSActive() || input.UnitsActive() || input.active.Load() != 1 || len(input.ps.subscribers) != 1 {
				t.Fatal("encoder shutdown raced direct PS admission")
			}
			reader.Stop()
			if input.Active() || input.ps.history != nil || input.units.history != nil {
				t.Fatal("retained demand or queue after the final PS reader left")
			}
			if _, ok := input.ResumeDirectPS(ctx, viewer); ok {
				t.Fatal("admitted a canceled session")
			}
		}
	})
}
