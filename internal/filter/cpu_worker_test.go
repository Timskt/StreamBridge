//go:build !lite && !liteweb

package filter

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestCPUSceneKeepsActiveWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l := NewLimiter(1)
		in, out := media.NewFanout(4), media.NewFanout(4)
		go RunLimited(ctx, scheduledMasks(), in, out, l)
		viewer := out.Subscribe(ctx)
		synctest.Wait()
		l.updateCPU(90, 96)
		ready, release := l.reserve()
		defer release()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !in.Active() || in.KeyframeEpoch() != 2 || l.Snapshot().Waiting != 1 || l.Snapshot().Active != 1 {
			t.Fatalf("scene transition lost the active worker: %+v", l.Snapshot())
		}
		viewer.Stop()
		synctest.Wait()
		if in.Active() || l.Snapshot().Active != 0 || l.Snapshot().Waiting != 1 {
			t.Fatal("new worker started under high load")
		}
		l.updateCPU(90, 85)
		select {
		case <-ready:
		default:
			t.Fatal("missing worker after recovery")
		}
	})
}

func TestCPULiveRecovery(t *testing.T) {
	frames := sample(t, media.CodecH264, "160x96", 20, 0, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l := NewLimiter(2)
	in, out := media.NewFanout(32), media.NewFanout(32)
	viewer, _ := out.SubscribeUnits(ctx)
	defer viewer.Stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunLimited(ctx, config.Filter{ID: "existing"}, in, out, l)
	}()
	waitActive(t, in, true)
	for _, u := range frames[:10] {
		in.PublishUnit(u)
	}
	first := nextUnit(t, viewer)
	if !first.Random || !first.Discontinuity {
		t.Fatal("missing initial IDR")
	}
	l.updateCPU(80, 96)
	queued := startFake(t, l, "pending")
	queued.output.Subscribe(ctx)
	waitLimit(t, l, LimitSnapshot{Max: 2, Active: 1, Waiting: 1, CPUBusy: true, CPUPercent: 96})
	if queued.input.Active() {
		t.Fatal("queued template subscribed to the source")
	}
	frames[10].Discontinuity = true
	for _, u := range frames[10:] {
		in.PublishUnit(u)
	}
	var recovered media.AccessUnit
	for !recovered.Discontinuity {
		recovered = nextUnit(t, viewer)
	}
	if !recovered.Random || recovered.PTS90k != frames[10].PTS90k || !in.Active() || queued.input.Active() {
		t.Fatal("source discontinuity yielded the active encoder under load")
	}
	for i := 11; i <= 15; i++ {
		if got := nextUnit(t, viewer); got.Discontinuity || got.PTS90k != frames[i].PTS90k {
			t.Fatalf("unexpected output after recovery at frame %d", i)
		}
	}
	l.updateCPU(80, 75)
	waitActive(t, queued.input, true)
	cancel()
	<-done
}
