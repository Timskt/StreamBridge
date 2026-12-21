package source

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"

	"streambridge/internal/status"
)

const (
	idle uint32 = iota
	connecting
	waitingKeyframe
	streaming
	retrying
)

type sourceStats struct {
	connected        status.Instant
	videoFrames      atomic.Uint64
	bytes            atomic.Uint64
	pts              atomic.Int64
	keyframeRequests atomic.Uint64
	state            atomic.Uint32
	lastFrame        status.Instant
	retries          atomic.Uint64
	lostPackets      atomic.Uint64
}

func (s *RTSPSource) Snapshot() status.Source {
	states := [...]string{"idle", "connecting", "waiting_keyframe", "streaming", "retrying"}
	now := time.Now()
	age := int64(-1)
	if last := s.stats.lastFrame.Load(); !last.IsZero() {
		age = max(0, int64(now.Sub(last)/time.Second))
	}
	flow := status.Flow{Generation: s.Generation, VideoFrames: s.stats.videoFrames.Load(), Bytes: s.stats.bytes.Load(), PTS90k: s.stats.pts.Load()}
	if start := s.stats.connected.Load(); !start.IsZero() {
		flow.ConnectedSeconds = max(0, int64(now.Sub(start)/time.Second))
	}
	return status.Source{ID: s.ID, Flow: flow, KeyframeRequests: s.stats.keyframeRequests.Load(), State: states[s.stats.state.Load()], LastFrameSeconds: age,
		LostPackets: s.stats.lostPackets.Load(), Retries: s.stats.retries.Load(), Overflows: s.Fanout.Overflows(),
		OversizedFrames: s.Fanout.OversizedFrames()}
}

// The source owns the only connection worker. Transitions are coalesced in
// Changes; always consult Active again, including after the idle timer fires.
func (s *RTSPSource) runOnDemand(ctx context.Context) error {
	for ctx.Err() == nil {
		s.stats.state.Store(idle)
		for !s.Fanout.Active() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-s.Fanout.Changes():
			}
		}
		pullCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- s.pull(pullCtx) }()
		s.waitIdle(ctx)
		cancel()
		if err := <-done; err != context.Canceled {
			return err
		}
	}
	return ctx.Err()
}

func (s *RTSPSource) waitIdle(ctx context.Context) {
	var timeout <-chan time.Time
	for {
		if s.Fanout.Active() {
			timeout = nil
		} else if timeout == nil {
			timeout = time.After(s.IdleTimeout)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.Fanout.Changes():
		case <-timeout:
			if !s.Fanout.Active() {
				return
			}
			timeout = nil
		}
	}
}

type videoSequence struct {
	started bool
	ssrc    uint32
	next    uint16
}

func (v *videoSequence) gap(pkt *rtp.Packet) bool {
	gap := v.started && (pkt.SSRC != v.ssrc || pkt.SequenceNumber != v.next)
	v.started = true
	v.ssrc = pkt.SSRC
	v.next = pkt.SequenceNumber + 1
	return gap
}
