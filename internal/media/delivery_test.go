package media

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestDeliveryClockOverlappingTargetsAndGaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFanout(4)
		clock := f.TrackDeliveries(true)
		wake := make(chan struct{}, 1)
		clock.Arm(3*time.Second, wake)
		one, two := f.Subscribe(t.Context()), f.Subscribe(t.Context())
		a := one.PublicationGuard(t.Context(), PSFrame{})
		b := two.PublicationGuard(t.Context(), PSFrame{})
		x := DeliveryTarget{Protocol: "rtsp", ID: "/x"}
		y := DeliveryTarget{Protocol: "gb28181", ID: "y"}
		a.VideoDelivered(x)
		time.Sleep(time.Second)
		b.VideoDelivered(y)
		time.Sleep(time.Second)
		b.VideoDelivered(y)
		if p := clock.Progress(true); p.Total != time.Second || !slices.Equal(p.Targets, []DeliveryTarget{y, x}) {
			t.Fatalf("only the second stream has delivered an interval: %+v", p)
		}
		time.Sleep(time.Second)
		a.VideoDelivered(x)
		b.VideoDelivered(y)
		if p := clock.Progress(false); p.Total != 3*time.Second || p.Continuous != p.Total || p.Targets != nil || len(wake) != 1 {
			t.Fatalf("overlapping streams must count [0,3] exactly once: %+v, wakes %d", p, len(wake))
		}
		<-wake
		one.Stop()
		time.Sleep(time.Second)
		a.VideoDelivered(x)
		b.VideoDelivered(y)
		if p := clock.Progress(true); p.Total != 4*time.Second || !slices.Equal(p.Targets, []DeliveryTarget{y}) || len(wake) != 0 {
			t.Fatalf("retired writer came back or notification repeated: %+v", p)
		}
		b.EndDelivery()
		if p := clock.Progress(true); p.Live || p.Stalled || p.Continuous != 0 || p.Total != 4*time.Second || len(p.Targets) != 0 {
			t.Fatalf("idle grace was counted: %+v", p)
		}
		time.Sleep(time.Minute)
		b.VideoDelivered(y)
		time.Sleep(time.Second)
		b.VideoDelivered(y)
		time.Sleep(deliveryStall + time.Nanosecond)
		if p := clock.Progress(true); p.Live || !p.Stalled || p.Total != 5*time.Second || p.Continuous != 0 || len(p.Targets) != 0 {
			t.Fatalf("interruption was charged: %+v", p)
		}
		b.VideoDelivered(y)
		time.Sleep(time.Second)
		b.VideoDelivered(y)
		if p := clock.Progress(false); !p.Live || p.Total != 6*time.Second || p.Continuous != time.Second {
			t.Fatalf("clock after resuming: %+v", p)
		}
		two.Stop()
		if clock.points != nil {
			t.Fatal("last subscription retained writer references")
		}
	})
}

func TestDeliveryClockRejectsStaleAndDetachedFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFanout(4)
		sub := f.Subscribe(t.Context())
		defer sub.Stop()
		guard := sub.PublicationGuard(t.Context(), PSFrame{})
		target := DeliveryTarget{Protocol: "gb28181", ID: "one"}
		guard.VideoDelivered(target)
		clock := f.TrackDeliveries(true)
		time.Sleep(time.Second)
		guard.VideoDelivered(target)
		time.Sleep(time.Second)
		f.Flush()
		guard.VideoDelivered(target)
		if p := clock.Progress(false); p.Total != 0 {
			t.Fatalf("stale frame advanced the clock: %+v", p)
		}
		current := sub.PublicationGuard(t.Context(), PSFrame{generation: f.Generation()})
		current.VideoDelivered(target)
		wake := make(chan struct{}, 1)
		clock.Arm(time.Second, wake)
		if len(wake) != 1 || f.TrackDeliveries(true) != clock {
			t.Fatal("lost a threshold crossed during reconfiguration")
		}
		f.TrackDeliveries(false)
		time.Sleep(time.Second)
		current.VideoDelivered(target)
		if clock.Progress(false).Total != time.Second || f.TrackDeliveries(true).Progress(false).Live {
			t.Fatal("re-enabling tracking reused stale progress")
		}
	})
}

func TestDeliveryClocksTrackSpecifiedOutputsAndUnion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFanout(4)
		x := DeliveryTarget{Protocol: "rtsp", ID: "/x"}
		y := DeliveryTarget{Protocol: "gb28181", ID: "y"}
		all := f.TrackDeliveries(true, x, y)
		xClock, yClock := f.DeliveryClock(x), f.DeliveryClock(y)
		if xClock == nil || yClock == nil || xClock == yClock || xClock == all || yClock == all {
			t.Fatal("each reporting scope must have its own clock")
		}
		wake := make(chan struct{}, 1)
		xClock.Arm(3*time.Second, wake)
		one, two := f.Subscribe(t.Context()), f.Subscribe(t.Context())
		defer one.Stop()
		defer two.Stop()
		a := one.PublicationGuard(t.Context(), PSFrame{})
		b := two.PublicationGuard(t.Context(), PSFrame{})
		b.VideoDelivered(y)
		time.Sleep(time.Second)
		b.VideoDelivered(y)
		a.VideoDelivered(x)
		time.Sleep(time.Second)
		a.VideoDelivered(x)
		b.VideoDelivered(y)
		if p := xClock.Progress(true); p.Total != time.Second || p.Frames != 2 || !slices.Equal(p.Targets, []DeliveryTarget{x}) {
			t.Fatalf("selected output counted a different writer: %+v", p)
		}
		if p := yClock.Progress(true); p.Total != 2*time.Second || p.Frames != 3 || !slices.Equal(p.Targets, []DeliveryTarget{y}) {
			t.Fatalf("second output did not have independent progress: %+v", p)
		}
		if p := all.Progress(true); p.Total != 2*time.Second || p.Frames != 5 || !slices.Equal(p.Targets, []DeliveryTarget{y, x}) {
			t.Fatalf("union double-counted overlapping writes: %+v", p)
		}
		if f.TrackDeliveries(false, y) != nil || f.DeliveryClock(x) != nil || f.DeliveryClock(y) != yClock {
			t.Fatal("retiring one clock discarded a clock still in use")
		}
		time.Sleep(time.Second)
		a.VideoDelivered(x)
		b.VideoDelivered(y)
		if p := xClock.Progress(false); p.Total != time.Second || len(wake) != 0 || xClock.wake != nil {
			t.Fatalf("detached clock retained its wakeup or advanced: %+v", p)
		}
		f.TrackDeliveries(false, x, y)
		current := f.DeliveryClock(x)
		if current == xClock || current.Progress(false).Live || f.DeliveryClock(y) != yClock {
			t.Fatal("reattachment must start a fresh timeline only for the restored clock")
		}
		a.VideoDelivered(x)
		a.EndDelivery()
		if p := current.Progress(true); p.Live || p.Total != 0 || len(p.Targets) != 0 {
			t.Fatalf("ending delivery left the selected writer live: %+v", p)
		}
		if p := yClock.Progress(false); !p.Live || p.Total != 3*time.Second {
			t.Fatalf("ending one writer disturbed the other clock: %+v", p)
		}
	})
}

func BenchmarkDeliveryClockWrite(b *testing.B) {
	f := NewFanout(4)
	f.TrackDeliveries(true)
	sub := f.Subscribe(b.Context())
	defer sub.Stop()
	guard := sub.PublicationGuard(b.Context(), PSFrame{})
	target := DeliveryTarget{Protocol: "gb28181", ID: "main"}
	guard.VideoDelivered(target)
	b.ReportAllocs()
	for b.Loop() {
		guard.VideoDelivered(target)
	}
}
