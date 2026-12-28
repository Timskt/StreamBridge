//go:build !lite && !liteweb

package filter

import (
	"context"
	"sync"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// A fake source never delivers a keyframe, so no test here requires FFmpeg.
// Its upstream subscription marks exactly when its worker was admitted.
type fakeRendition struct {
	input, output *media.Fanout
	cancel        context.CancelFunc
	done          chan struct{}
}

func startFake(t *testing.T, limiter *Limiter, id string) *fakeRendition {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &fakeRendition{input: media.NewFanout(4), output: media.NewFanout(4), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		RunLimited(ctx, config.Filter{ID: id}, r.input, r.output, limiter)
	}()
	t.Cleanup(func() { r.stop(t) })
	return r
}

func (r *fakeRendition) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(time.Second):
		t.Fatal("blocked on cancellation")
	}
}

func waitLimit(t *testing.T, l *Limiter, want LimitSnapshot) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for got := l.Snapshot(); got != want; got = l.Snapshot() {
		if got.Active < 0 || got.Waiting < 0 || got.Max > 0 && got.Active > got.Max || time.Now().After(deadline) {
			t.Fatalf("unexpected limiter status %+v, want %+v", got, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLimiterQueueCancellationAndIdle(t *testing.T) {
	l := NewLimiter(1)
	first := startFake(t, l, "first")
	reserved, ok := first.output.Reserve(t.Context())
	if !ok {
		t.Fatal("reserve viewer")
	}
	waitLimit(t, l, LimitSnapshot{Max: 1})
	reserved.Start()
	secondViewer := first.output.Subscribe(t.Context())
	waitActive(t, first.input, true)
	var pending []*fakeRendition
	var viewers []media.Subscriber
	for i, id := range []string{"next", "cancel", "last", "withdraw"} {
		r := startFake(t, l, id)
		pending = append(pending, r)
		viewers = append(viewers, r.output.Subscribe(t.Context()))
		waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1, Waiting: i + 1})
		if r.input.Active() {
			t.Fatal("queued worker subscribed to its source")
		}
	}
	pending[1].stop(t)
	waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1, Waiting: 3})
	viewers[3].Stop()
	waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1, Waiting: 2})
	reserved.Stop()
	if !first.input.Active() {
		t.Fatal("slot released before final viewer left")
	}
	secondViewer.Stop()
	waitActive(t, pending[0].input, true)
	if first.input.Active() || pending[2].input.Active() {
		t.Fatal("incorrect admission order or active cap")
	}
	waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1, Waiting: 1})
	another := first.output.Subscribe(t.Context())
	waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1, Waiting: 2})
	pending[0].stop(t)
	waitActive(t, pending[2].input, true)
	if first.input.Active() {
		t.Fatal("resubscribed worker skipped queue")
	}
	viewers[2].Stop()
	waitActive(t, first.input, true)
	another.Stop()
	waitLimit(t, l, LimitSnapshot{Max: 1})
}

func TestLimiterFailureYieldsAndRecovers(t *testing.T) {
	l := NewLimiter(1)
	first := startFake(t, l, "broken")
	first.output.Subscribe(t.Context())
	waitActive(t, first.input, true)
	second := startFake(t, l, "next")
	viewer := second.output.Subscribe(t.Context())
	waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1, Waiting: 1})
	// Invalid SPS makes inspect fail before any executable is started.
	first.input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{7}}})
	waitActive(t, second.input, true)
	if first.input.Active() {
		t.Fatal("upstream still held after error")
	}
	viewer.Stop()
	waitLimit(t, l, LimitSnapshot{Max: 1})
	waitActive(t, first.input, true)
	waitLimit(t, l, LimitSnapshot{Max: 1, Active: 1})
	first.stop(t)
	waitLimit(t, l, LimitSnapshot{Max: 1})
}

func TestLimiterUnlimited(t *testing.T) {
	for _, l := range []*Limiter{nil, NewLimiter(0)} {
		for _, id := range []string{"A", "B", "C"} {
			r := startFake(t, l, id)
			r.output.Subscribe(t.Context())
			waitActive(t, r.input, true)
		}
		if l != nil {
			waitLimit(t, l, LimitSnapshot{Active: 3})
		}
	}
}

func TestLimiterHandoffRace(t *testing.T) {
	l := NewLimiter(2)
	for range 100 {
		_, releaseFirst := l.reserve()
		_, releaseSecond := l.reserve()
		_, withdraw := l.reserve()
		next, releaseNext := l.reserve()
		var wg sync.WaitGroup
		wg.Go(releaseFirst)
		wg.Go(withdraw)
		wg.Wait()
		select {
		case <-next:
		default:
			t.Fatal("cancellation blocked next admission")
		}
		waitLimit(t, l, LimitSnapshot{Max: 2, Active: 2})
		releaseSecond()
		releaseNext()
		waitLimit(t, l, LimitSnapshot{Max: 2})
	}
}

func TestPreviewYieldsToLiveAndCPU(t *testing.T) {
	for _, reason := range []string{"cpu", "live"} {
		t.Run(reason, func(t *testing.T) {
			l := NewLimiter(1)
			preview, cancel := context.WithCancel(t.Context())
			defer cancel()
			release, ok := l.TryPreview(cancel)
			if !ok {
				t.Fatal("spare slot refused")
			}
			if reason == "cpu" {
				l.updateCPU(80, 81)
			}
			ready, finish := l.reserve()
			defer finish()
			if preview.Err() == nil || l.Snapshot().PreviewYields != 1 {
				t.Fatal("preview was not preempted exactly once")
			}
			select {
			case <-ready:
				t.Fatal("live encoder admitted before preview exit")
			default:
			}
			release()
			if reason == "cpu" {
				select {
				case <-ready:
					t.Fatal("CPU guard bypassed")
				default:
				}
				l.updateCPU(80, 75)
			}
			select {
			case <-ready:
			case <-time.After(time.Second):
				t.Fatal("live encoder still waiting")
			}
			if _, ok := l.TryPreview(cancel); ok {
				t.Fatal("preview displaced live encoder")
			}
		})
	}
}
