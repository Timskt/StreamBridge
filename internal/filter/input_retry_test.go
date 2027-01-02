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

func failRenditions(t *testing.T, input *media.Fanout, limit *Limiter) {
	t.Helper()
	if !input.UnitsActive() {
		t.Fatal("expected active filter before sending malformed SPS")
	}
	if err := input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{7}}}); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	if input.Active() || limit.Snapshot().Active != 0 {
		t.Fatal("failed filter retained a subscription or encoder slot")
	}
}

func TestInputPathRetryDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		input, output := media.NewFanout(1), media.NewFanout(1)
		input.AnnounceInputPath(false)
		limit := NewLimiter(1)
		viewer := output.Subscribe(ctx)
		go RunLimited(ctx, config.Filter{ID: "private"}, input, output, limit)
		synctest.Wait()
		wait := func(d time.Duration) {
			t.Helper()
			time.Sleep(d - time.Nanosecond)
			synctest.Wait()
			if input.Active() || limit.Snapshot().Active != 0 {
				t.Fatalf("retry before %s", d)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if !input.UnitsActive() || limit.Snapshot().Active != 1 {
				t.Fatalf("no retry after %s", d)
			}
		}

		failRenditions(t, input, limit)
		input.AnnounceInputPath(true)
		wait(time.Second)
		failRenditions(t, input, limit)
		input.AnnounceInputPath(true) // reconnect to the same backup
		wait(2 * time.Second)

		// A burst shortens the four-second wait once. There is no queued
		// notification to consume on the next failure, nor a stale timer.
		failRenditions(t, input, limit)
		for _, backup := range []bool{false, true, false} {
			input.AnnounceInputPath(backup)
			synctest.Wait()
		}
		wait(time.Second)
		failRenditions(t, input, limit)
		wait(8 * time.Second)
		failRenditions(t, input, limit)
		wait(15 * time.Second)

		// Even a switch just before the cap must not postpone the retry.
		failRenditions(t, input, limit)
		time.Sleep(15*time.Second - time.Nanosecond)
		input.AnnounceInputPath(true)
		synctest.Wait()
		if !input.UnitsActive() {
			t.Fatal("late switch delayed admission")
		}
		failRenditions(t, input, limit)
		beforeStop := input.KeyframeEpoch()
		viewer.Stop()
		synctest.Wait()
		input.AnnounceInputPath(false)
		time.Sleep(time.Minute)
		synctest.Wait()
		if input.Active() || input.KeyframeEpoch() != beforeStop || limit.Snapshot() != (LimitSnapshot{Max: 1}) {
			t.Fatal("retry survived the last viewer")
		}
	})
}

func TestInputPathRetrySharesNotificationAndQueuesFairly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		input := media.NewFanout(1)
		if input.WatchInputPath() != nil {
			t.Fatal("single-path inputs must not allocate notifications")
		}
		input.AnnounceInputPath(true)
		limit := NewLimiter(2)
		for _, id := range []string{"a", "b"} {
			output := media.NewFanout(1)
			output.Subscribe(ctx)
			go RunLimited(ctx, config.Filter{ID: id}, input, output, limit)
		}
		synctest.Wait()
		failRenditions(t, input, limit)
		time.Sleep(time.Second)
		synctest.Wait()
		failRenditions(t, input, limit)
		time.Sleep(1500 * time.Millisecond)
		if changed := input.WatchInputPath(); changed == nil || changed != input.WatchInputPath() {
			t.Fatal("failed renditions did not share the input notification")
		}
		_, releaseFirst := limit.reserve()
		_, releaseSecond := limit.reserve()
		older, releaseOlder := limit.reserve()
		input.AnnounceInputPath(false)
		synctest.Wait()
		if limit.Snapshot().Waiting != 3 || input.Active() {
			t.Fatal("switch must wake both failed filters without admitting them")
		}
		releaseFirst()
		synctest.Wait()
		select {
		case <-older:
		default:
			t.Fatal("retry skipped an older waiting template")
		}
		limit.updateCPU(80, 90)
		releaseSecond()
		releaseOlder()
		synctest.Wait()
		if got := limit.Snapshot(); input.Active() || got != (LimitSnapshot{Max: 2, Waiting: 2, CPUBusy: true, CPUPercent: 90}) {
			t.Fatalf("retry bypassed CPU load protection: %+v", got)
		}
		limit.updateCPU(80, 75)
		synctest.Wait()
		if got := limit.Snapshot(); !input.UnitsActive() || input.KeyframeEpoch() != 6 || got != (LimitSnapshot{Max: 2, Active: 2, CPUPercent: 75}) {
			t.Fatalf("expected two admissions and independent keyframe requests: %+v, epoch %d", got, input.KeyframeEpoch())
		}
		cancel()
		synctest.Wait()
		if input.Active() || limit.Snapshot() != (LimitSnapshot{Max: 2, CPUPercent: 75}) {
			t.Fatal("cancellation retained the source or limiter")
		}
	})
}
