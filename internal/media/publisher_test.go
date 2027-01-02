package media

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

type testSender struct {
	writes chan AccessUnit
	closed chan struct{}
}

func (s *testSender) Send(u AccessUnit, guard PublicationGuard) error {
	if !guard.Current() {
		return ErrPublicationSuperseded
	}
	s.writes <- u
	return nil
}

func (s *testSender) Compatible(*Fanout, AccessUnit) bool { return true }
func (s *testSender) Done() <-chan struct{}               { return nil }
func (s *testSender) Close()                              { close(s.closed) }

func publishRandom(pts int64, id byte) AccessUnit {
	return AccessUnit{Codec: CodecH264, Random: true, PTS90k: pts, DTS90k: pts,
		NALUs: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce}, {0x65, id}}}
}

func waitForPublishInput(t *testing.T, input *Fanout) {
	t.Helper()
	deadline := time.After(time.Second)
	for !input.UnitsActive() {
		select {
		case <-input.Changes():
		case <-deadline:
			t.Fatal("publisher did not subscribe to the new rendition")
		}
	}
}

func TestPublisherDropsSupersededKeyframeDuringHandshake(t *testing.T) {
	for _, sameBranch := range []bool{false, true} {
		name := "binding-change"
		if sameBranch {
			name = "filter-restart"
		}
		t.Run(name, func(t *testing.T) { testPublisherDuringHandshake(t, sameBranch) })
	}
}

func testPublisherDuringHandshake(t *testing.T, sameBranch bool) {
	raw, masked := NewFanout(8), NewLimitedFanout(Limits{QueueSize: 8, MaxSessions: 1})
	input := NewPublisherInput(raw)
	sender := &testSender{writes: make(chan AccessUnit, 8), closed: make(chan struct{})}
	opening, connected := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- input.Publish(ctx, func(ctx context.Context, _ *Fanout, _ AccessUnit) (UnitSender, error) {
			close(opening)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-connected:
				return sender, nil
			}
		})
	}()
	waitForPublishInput(t, raw)
	raw.PublishUnit(publishRandom(90000, 1))
	select {
	case <-opening:
	case <-ctx.Done():
		t.Fatal("never started negotiation")
	}
	if sameBranch {
		// Editing the same filter restarts the encoder and flushes its
		// existing fanout, even if a publisher already took the first IDR.
		raw.Flush()
		masked = raw
	} else {
		input.ReplaceInput(masked)
		if raw.Active() {
			t.Fatal("old source left active during negotiation")
		}
	}
	close(connected)
	waitForPublishInput(t, masked)
	masked.PublishUnit(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 2}}})
	partial := publishRandom(12000, 3)
	partial.NALUs = partial.NALUs[:2]
	masked.PublishUnit(partial)
	masked.PublishUnit(publishRandom(24000, 4))
	select {
	case frame := <-sender.writes:
		if frame.PTS90k != 24000 || frame.NALUs[2][1] != 4 {
			t.Fatalf("published stale media or undecodable unit after input change: %+v", frame)
		}
	case <-ctx.Done():
		t.Fatal("new rendition never reached the receiver")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected shutdown: %v", err)
	}
	select {
	case <-sender.closed:
	default:
		t.Fatal("publisher left the sender connected")
	}
	if masked.Active() {
		t.Fatal("new rendition subscription leaked")
	}
}

func TestPublisherRejectsFullReplacementAndReleasesOldInput(t *testing.T) {
	raw, masked := NewFanout(8), NewLimitedFanout(Limits{QueueSize: 8, MaxSessions: 1})
	reserved, ok := masked.ReserveUnits(t.Context())
	if !ok {
		t.Fatal("reserve test input")
	}
	defer reserved.Stop()
	input := NewPublisherInput(raw)
	sender := &testSender{writes: make(chan AccessUnit, 4), closed: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- input.Publish(ctx, func(context.Context, *Fanout, AccessUnit) (UnitSender, error) { return sender, nil })
	}()
	waitForPublishInput(t, raw)
	raw.PublishUnit(publishRandom(90000, 1))
	select {
	case <-sender.writes:
	case <-ctx.Done():
		t.Fatal("initial publisher failed")
	}
	input.ReplaceInput(masked)
	raw.PublishUnit(publishRandom(93000, 2))
	if err := <-done; err == nil || ctx.Err() != nil {
		t.Fatalf("full replacement should immediately stop the old connection: %v", err)
	}
	if raw.Active() || masked.Active() || len(sender.writes) != 0 {
		t.Fatal("full replacement left stale media active")
	}
}

type stalledSender struct {
	*testSender
	preparing   chan struct{}
	resume      chan struct{}
	afterCommit bool
}

func (s *stalledSender) Send(u AccessUnit, guard PublicationGuard) error {
	if u.NALUs[2][1] != 2 {
		return s.testSender.Send(u, guard)
	}
	if s.afterCommit {
		if err := s.testSender.Send(u, guard); err != nil {
			return err
		}
	}
	close(s.preparing)
	<-s.resume
	if s.afterCommit {
		return nil
	}
	return s.testSender.Send(u, guard)
}

func TestPublisherRebindDoesNotWaitForSlowSender(t *testing.T) {
	for _, sameBranch := range []bool{false, true} {
		name := "binding-change"
		if sameBranch {
			name = "filter-restart"
		}
		t.Run(name, func(t *testing.T) { testPublisherWithStalledSend(t, sameBranch) })
	}
}

func testPublisherWithStalledSend(t *testing.T, sameBranch bool) {
	raw, masked := NewFanout(8), NewFanout(8)
	input := NewPublisherInput(raw)
	sender := &stalledSender{
		testSender: &testSender{writes: make(chan AccessUnit, 4), closed: make(chan struct{})},
		preparing:  make(chan struct{}),
		resume:     make(chan struct{}),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	done := make(chan error, 1)
	go func() {
		done <- input.Publish(ctx, func(context.Context, *Fanout, AccessUnit) (UnitSender, error) {
			return sender, nil
		})
	}()
	defer func() {
		cancel()
		select {
		case <-sender.resume:
		default:
			close(sender.resume)
		}
		<-done
	}()
	waitForPublishInput(t, raw)
	raw.PublishUnit(publishRandom(90000, 1))
	select {
	case <-sender.writes:
	case <-ctx.Done():
		t.Fatal("initial publisher failed")
	}
	raw.PublishUnit(publishRandom(93000, 2))
	select {
	case <-sender.preparing:
	case <-ctx.Done():
		t.Fatal("sender did not reach the controlled stall")
	}
	rebound := make(chan struct{})
	go func() {
		if sameBranch {
			raw.Flush()
		} else {
			input.ReplaceInput(masked)
		}
		close(rebound)
	}()
	select {
	case <-rebound:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("rebinding waited for an in-progress send")
	}
	if sameBranch {
		masked = raw
	} else if raw.Active() {
		t.Fatal("old subscription remained active while the sender was stalled")
	}
	close(sender.resume)
	waitForPublishInput(t, masked)
	masked.PublishUnit(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 9}}})
	masked.PublishUnit(publishRandom(12000, 3))
	select {
	case frame := <-sender.writes:
		if frame.NALUs[2][1] != 3 || frame.PTS90k <= 90000 {
			t.Fatalf("stale frame sent or clock rewound across binding change: %+v", frame)
		}
	case <-ctx.Done():
		t.Fatal("publisher did not resume on the replacement input")
	}
}

func TestPublisherDeliveryIdentityChangesOnSameInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fanout := NewFanout(8)
		old, next := DeliveryTarget{Protocol: "srt", ID: "old"}, DeliveryTarget{Protocol: "srt", ID: "new"}
		all := fanout.TrackDeliveries(true, old, next)
		publisher := NewLivePublisher(fanout, old.Protocol, old.ID)
		sender := &stalledSender{
			testSender:  &testSender{writes: make(chan AccessUnit, 4), closed: make(chan struct{})},
			preparing:   make(chan struct{}),
			resume:      make(chan struct{}),
			afterCommit: true,
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		done := make(chan error, 1)
		go func() {
			done <- publisher.Publish(ctx, func(context.Context, *Fanout, AccessUnit) (UnitSender, error) { return sender, nil })
		}()
		defer func() {
			cancel()
			select {
			case <-sender.resume:
			default:
				close(sender.resume)
			}
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("publisher shutdown: %v", err)
			}
		}()
		read := func(want byte) {
			t.Helper()
			select {
			case frame := <-sender.writes:
				if frame.NALUs[2][1] != want {
					t.Fatalf("received wrong frame: %+v", frame)
				}
			case <-ctx.Done():
				t.Fatalf("frame %d did not reach the sender", want)
			}
			synctest.Wait()
		}
		check := func(clock *DeliveryClock, frames uint64, total time.Duration) {
			t.Helper()
			if progress := clock.Progress(true); progress.Frames != frames || progress.Total != total {
				t.Fatalf("want frames=%d total=%s, got %+v", frames, total, progress)
			}
		}
		waitForPublishInput(t, fanout)
		fanout.PublishUnit(publishRandom(90000, 1))
		read(1)
		oldClock, newClock := fanout.DeliveryClock(old), fanout.DeliveryClock(next)
		check(oldClock, 1, 0)
		time.Sleep(time.Second)
		fanout.PublishUnit(publishRandom(93000, 2))
		read(2)
		select {
		case <-sender.preparing:
		default:
			t.Fatal("sender did not block after submitting the old frame")
		}
		publisher.ReplaceBinding(fanout, next.ID)
		close(sender.resume)
		waitForPublishInput(t, fanout)
		check(oldClock, 1, 0)
		check(newClock, 0, 0)
		check(all, 1, 0)
		fanout.PublishUnit(publishRandom(96000, 3))
		read(3)
		time.Sleep(time.Second)
		fanout.PublishUnit(publishRandom(99000, 4))
		read(4)
		check(oldClock, 1, 0)
		check(newClock, 2, time.Second)
		check(all, 3, time.Second)
	})
}

func TestPublicationClockWrapBFramesAndAudio(t *testing.T) {
	var clock PublicationClock
	start := time.Now()
	first := publishRandom(1<<32-900, 1)
	first.Received = start
	clock.Adjust(first, false)
	key := publishRandom(0, 2)
	key.Received = start.Add(20 * time.Millisecond)
	key.DTS90k = -1800
	mapped, ok := clock.Adjust(key, true)
	if !ok || mapped.DTS90k != first.PTS90k+1800 || mapped.PTS90k-mapped.DTS90k != 1800 || uint32(mapped.PTS90k) != 2700 {
		t.Fatalf("replacement clock did not cross the wire wrap correctly: %+v", mapped)
	}
	for _, pts := range []int64{10800, 7200} {
		frame, ok := clock.Adjust(AccessUnit{Codec: CodecH264, PTS90k: pts, DTS90k: 3600}, false)
		if !ok || frame.PTS90k != mapped.PTS90k+pts || frame.DTS90k != mapped.PTS90k+3600 {
			t.Fatalf("B-frame order was changed: %+v", frame)
		}
	}
	audio := AccessUnit{Codec: CodecG711A, PTS90k: 1800, DTS90k: 1800}
	if frame, ok := clock.Adjust(audio, false); !ok || frame.PTS90k != mapped.PTS90k+audio.PTS90k {
		t.Fatalf("audio/video skew changed: %+v", frame)
	}
	if _, ok := clock.Adjust(audio, false); ok {
		t.Fatal("duplicate audio was replayed")
	}
}
