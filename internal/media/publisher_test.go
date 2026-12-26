package media

import (
	"context"
	"errors"
	"testing"
	"time"
)

type testSender struct {
	writes chan AccessUnit
	closed chan struct{}
}

func (s *testSender) Send(u AccessUnit) error {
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
