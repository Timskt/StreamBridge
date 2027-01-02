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
