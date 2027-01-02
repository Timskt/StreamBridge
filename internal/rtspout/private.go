package rtspout

import (
	"context"
	"errors"
	"sync"

	"github.com/bluenviron/gortsplib/v5"

	"streambridge/internal/media"
)

// A private route shares only the track description. It never submits an RTP
// packet to the ServerStream, even when exactly one viewer is connected.
type privateRoute struct {
	ctx     context.Context
	params  parameters
	readers sync.WaitGroup
}

func newPrivateRoute(parent context.Context, video media.Codec, audio string) (*privateRoute, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	p := parameters{tracks: tracks{video: video}}
	switch audio {
	case "g711a":
		p.audio, p.rate, p.channels = media.CodecG711A, 8000, 1
	case "g711u":
		p.audio, p.rate, p.channels = media.CodecG711U, 8000, 1
	}
	return &privateRoute{ctx: ctx, params: p}, cancel
}

// DESCRIBE and SETUP require no file, worker or slot. The source always sends
// parameter sets in-band on the first random access picture after PLAY.
func (r *stream) ensurePrivate() (*gortsplib.ServerStream, error) {
	server, err := r.owner.currentServer()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired || r.private.ctx.Err() != nil {
		return nil, errRouteRetired
	}
	if r.stream == nil {
		r.stream, err = initializeStream(server, r.private.params)
	}
	return r.stream, err
}

// Keep the packetizer and wire clock across PAUSE. Each new PLAY starts the
// program at its first picture, while this RTSP session's SSRC, sequence and
// timestamps continue forward. Only the sending goroutine touches these two
// fields, and PAUSE waits for it before the next PLAY can be handled.
type privateReader struct {
	encoder packetizer
	clock   media.PublicationClock
	start   func()
	cancel  context.CancelFunc
	done    <-chan struct{}
}

// Called with r.mu held, so registration cannot race retirement and Wait.
func (r *stream) reservePrivate(session *gortsplib.ServerSession, state *serverSession) bool {
	v := state.private
	if v == nil {
		v = &privateReader{}
		if err := v.encoder.init(r.private.params); err != nil {
			return false
		}
	}
	ctx, cancel := context.WithCancel(r.private.ctx)
	input, release, err := r.currentInput().NewViewer(ctx)
	if err != nil {
		cancel()
		return false
	}
	sub, ok := input.ReserveUnits(ctx)
	if !ok {
		cancel()
		release()
		return false
	}
	done := make(chan struct{})
	v.start, v.cancel, v.done = sub.Start, cancel, done
	state.private = v
	output := newTarget(session, session.Medias())
	r.private.readers.Add(1)
	go func() {
		defer r.private.readers.Done()
		defer close(done)
		defer release()
		defer sub.Stop()
		defer cancel()
		v.send(ctx, sub, output, r.private.params, r.path)
		if ctx.Err() == nil {
			// EOF, an incompatible track or a failed writer affects only this reader.
			session.Close()
		}
	}()
	return true
}

func (v *privateReader) activate() {
	if v.start != nil {
		v.start()
		v.start = nil
	}
}

func (v *privateReader) stop() <-chan struct{} {
	v.cancel()
	v.start, v.cancel = nil, nil
	return v.done
}

func (v *privateReader) send(ctx context.Context, sub media.Subscriber, output *target, params parameters, path string) {
	var gate media.UnitGate
	switched := true
	// Frames drains the final pictures on ViewerDone. Cancellation from a
	// retired route or a client that never completed PLAY exits immediately.
	for frame := range sub.Frames(ctx) {
		if !gate.Accept(sub, frame) {
			continue
		}
		unit := frame.Unit
		if unit.IsVideo() && unit.Codec != params.video || unit.IsAudio() && unit.Codec != params.audio {
			return
		}
		guard := sub.PublicationGuard(ctx, frame)
		if !guard.Current() {
			gate = media.UnitGate{}
			continue
		}
		adjusted, send := v.clock.Adjust(*unit, switched)
		if !send {
			continue
		}
		packets, err := v.encoder.encode(params, &adjusted)
		if err != nil {
			return
		}
		if err := output.write(packets, guard); errors.Is(err, media.ErrPublicationSuperseded) {
			gate = media.UnitGate{}
			switched = true
			continue
		} else if err != nil {
			return
		}
		if unit.IsVideo() && output.video != nil && len(packets.packets) > 0 {
			guard.VideoDelivered(media.DeliveryTarget{Protocol: "rtsp", ID: path})
		}
		switched = false
	}
}
