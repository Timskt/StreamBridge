package media

import (
	"context"
	"testing"
	"time"
)

func TestFanoutOverflowMarksRecoveryWithoutMutatingSharedFrame(t *testing.T) {
	f := NewFanout(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := f.Subscribe(ctx)
	last := PSFrame{Timestamp90k: 99}
	for i := 0; i < 100; i++ {
		frame := PSFrame{Timestamp90k: uint32(i)}
		if i == 99 {
			last = frame
		}
		f.Publish(frame)
	}
	if last.Discontinuity {
		t.Fatal("fanout mutated the caller's shared frame")
	}
	select {
	case unit := <-sub.C:
		if unit.Timestamp90k != 99 {
			t.Fatalf("expected newest unit, got %d", unit.Timestamp90k)
		}
		if !unit.Discontinuity || !unit.RecoveryRequired {
			t.Fatalf("overflow frame must require random-access recovery: %+v", unit)
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber was blocked")
	}
}

func TestFanoutStopClosesSubscriber(t *testing.T) {
	f := NewFanout(1)
	sub := f.Subscribe(context.Background())
	sub.Stop()
	select {
	case _, ok := <-sub.C:
		if ok {
			t.Fatal("subscriber channel remains open")
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber channel was not closed")
	}
}
