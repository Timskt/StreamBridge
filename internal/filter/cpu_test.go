package filter

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestCPUUsage(t *testing.T) {
	before := cpuTimes{total: 1000, idle: 100}
	for _, tc := range []struct {
		after cpuTimes
		want  int
		ok    bool
	}{
		{cpuTimes{1100, 100}, 100, true},
		{cpuTimes{1100, 200}, 0, true},
		{cpuTimes{1300, 101}, 99, true},
		{cpuTimes{1100, 110}, 90, true},
		{before, 0, false},
		{cpuTimes{1001, 99}, 0, false},
		{cpuTimes{900, 110}, 0, false},
		{cpuTimes{1100, 201}, 0, false},
		{cpuTimes{^uint64(0), 101}, 0, false},
	} {
		if got, ok := tc.after.usageSince(before); got != tc.want || ok != tc.ok {
			t.Fatalf("counter %+v, got %d/%t, want %d/%t", tc.after, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCPUAdmission(t *testing.T) {
	l := NewLimiter(2)
	_, first := l.reserve()
	_, second := l.reserve()
	queued, cancel := l.reserve()
	if !l.ShouldYield() {
		t.Fatal("expected normal handoff")
	}
	l.updateCPU(80, 80)
	if l.ShouldYield() || l.Snapshot() != (LimitSnapshot{Max: 2, Active: 2, Waiting: 1, CPUBusy: true, CPUPercent: 80}) {
		t.Fatalf("load interrupted an active slot: %+v", l.Snapshot())
	}
	first()
	second()
	a, releaseA := l.reserve()
	b, releaseB := l.reserve()
	c, releaseC := l.reserve()
	cancel()
	l.updateCPU(80, 76)
	if a == nil || b == nil || c == nil || l.Snapshot() != (LimitSnapshot{Max: 2, Waiting: 3, CPUBusy: true, CPUPercent: 76}) {
		t.Fatalf("admitted before recovery: %+v", l.Snapshot())
	}
	l.updateCPU(80, 75)
	for _, granted := range []<-chan struct{}{a, b} {
		select {
		case <-granted:
		default:
			t.Fatal("unused capacity after recovery")
		}
	}
	select {
	case <-queued:
		t.Fatal("withdrawn worker received a slot")
	case <-c:
		t.Fatal("concurrency bound exceeded")
	default:
	}
	if l.Snapshot() != (LimitSnapshot{Max: 2, Active: 2, Waiting: 1, CPUPercent: 75}) {
		t.Fatalf("unexpected admission count: %+v", l.Snapshot())
	}
	l.updateCPU(80, 99)
	releaseA()
	if l.Snapshot().Active != 1 || l.Snapshot().Waiting != 1 {
		t.Fatal("releasing a queued grant bypassed CPU gate")
	}
	l.updateCPU(80, 25)
	select {
	case <-c:
	default:
		t.Fatal("queued worker was not resumed")
	}
	releaseB()
	releaseC()
}

func TestCPUWatchRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l := NewLimiter(0)
		samples := []cpuTimes{{100, 10}, {200, 20}, {300, 40}, {}, {}, {}, {400, 60}, {500, 60}}
		go l.watchCPU(ctx, 82, func() cpuTimes {
			value := samples[0]
			samples = samples[1:]
			return value
		})
		synctest.Wait()
		step := func() {
			time.Sleep(time.Second)
			synctest.Wait()
		}
		if l.Snapshot() != (LimitSnapshot{}) {
			t.Fatal("initial sample should only establish baseline")
		}
		step()
		a, releaseA := l.reserve()
		b, releaseB := l.reserve()
		if a == nil || b == nil || !l.Snapshot().CPUBusy || l.Snapshot().CPUPercent != 90 {
			t.Fatal("unlimited mode bypassed CPU gate")
		}
		for range 3 { // one within hysteresis, two missing intervals
			step()
			if !l.Snapshot().CPUBusy || l.Snapshot().Waiting != 2 {
				t.Fatal("short gap triggered early admission")
			}
		}
		step()
		if l.Snapshot() != (LimitSnapshot{Active: 2}) {
			t.Fatal("lost CPU sampling left workers blocked")
		}
		step()
		step()
		c, releaseC := l.reserve()
		if c == nil || !l.Snapshot().CPUBusy {
			t.Fatal("CPU sampling did not resume")
		}
		cancel()
		synctest.Wait()
		if l.Snapshot() != (LimitSnapshot{Active: 3}) {
			t.Fatal("watch cancellation left workers blocked")
		}
		releaseA()
		releaseB()
		releaseC()
	})
}

func TestCPUOffAndThresholds(t *testing.T) {
	var l Limiter
	l.WatchCPU(t.Context(), 0)
	(*Limiter)(nil).WatchCPU(t.Context(), 90)
	data, err := json.Marshal(l.Snapshot())
	if err != nil || string(data) != `{"max":0,"active":0,"waiting":0}` {
		t.Fatalf("disabled snapshot changed: %s %v", data, err)
	}
	for _, threshold := range []int{1, 5, 100} {
		l.updateCPU(threshold, threshold)
		if !l.Snapshot().CPUBusy {
			t.Fatal("did not pause at threshold")
		}
		l.updateCPU(threshold, 0)
		if l.Snapshot().CPUBusy {
			t.Fatal("did not resume at idle")
		}
	}
}

func TestCPUConcurrentHandoff(t *testing.T) {
	l := NewLimiter(1)
	for range 100 {
		_, release := l.reserve()
		l.updateCPU(90, 97)
		_, withdraw := l.reserve()
		ready, next := l.reserve()
		var wg sync.WaitGroup
		wg.Go(release)
		wg.Go(withdraw)
		wg.Go(func() { l.updateCPU(90, 0) })
		wg.Wait()
		select {
		case <-ready:
		default:
			t.Fatal("missed handoff after cancellation")
		}
		next()
		if l.Snapshot() != (LimitSnapshot{Max: 1}) {
			t.Fatal("leaked slot")
		}
	}
}
