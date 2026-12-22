package rtspout

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"streambridge/internal/media"
)

const idleGrace = 10 * time.Second

var errRouteRetired = errors.New("RTSP route was replaced")

type stream struct {
	owner       *Server
	path        string
	route       Route
	input       atomic.Pointer[media.Fanout]
	mu          sync.Mutex
	ready       chan struct{}
	startErr    error
	worker      context.CancelFunc
	done        chan struct{}
	stream      *gortsplib.ServerStream
	viewers     map[*gortsplib.ServerSession]*target
	pending     int // DESCRIBE, SETUP or PAUSE
	waiting     int // PLAY in progress or awaiting a keyframe
	changed     chan struct{}
	inputSwitch chan inputSwitch
	retired     bool
}

type inputSwitch struct {
	input      *media.Fanout
	subscriber media.Subscriber
	applied    chan struct{}
}

func newStream(owner *Server, path string, route Route) *stream {
	r := &stream{owner: owner, path: path, route: route,
		viewers: make(map[*gortsplib.ServerSession]*target), changed: make(chan struct{}, 1)}
	r.input.Store(route.Input)
	return r
}

func (r *stream) currentInput() *media.Fanout { return r.input.Load() }

// replaceInput keeps the RTSP ServerStream and all viewer sessions alive while
// moving the reader to a new fanout. If it cannot reserve a new subscription,
// the route must be replaced so its viewers cannot keep seeing the old input.
func (r *stream) replaceInput(input *media.Fanout) bool {
	for {
		r.mu.Lock()
		if r.currentInput() == input {
			r.mu.Unlock()
			return true
		}
		requests, done := r.inputSwitch, r.done
		if requests == nil {
			r.input.Store(input)
			r.mu.Unlock()
			return true
		}
		r.mu.Unlock()
		subscriber, ok := input.ReserveUnits(r.owner.ctx)
		if !ok {
			return false
		}
		req := inputSwitch{input: input, subscriber: subscriber, applied: make(chan struct{})}
		select {
		case requests <- req:
		case <-done:
			subscriber.Stop()
			continue
		case <-r.owner.ctx.Done():
			subscriber.Stop()
			return false
		}
		// Receiving the request transfers ownership to this worker. It
		// closes applied before checking cancellation or dropping the slot.
		<-req.applied
		return true
	}
}

func (r *stream) setInput(input *media.Fanout) {
	r.mu.Lock()
	r.input.Store(input)
	r.mu.Unlock()
}

func (r *stream) notify() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *stream) addPending(conn *gortsplib.ServerConn) {
	r.owner.mu.Lock()
	if previous := r.owner.pending[conn]; previous != r {
		if previous != nil {
			previous.removePendingCount()
		}
		r.owner.pending[conn] = r
		r.addPendingCount()
	}
	r.owner.mu.Unlock()
}

func (r *stream) removePending(conn *gortsplib.ServerConn) {
	r.owner.mu.Lock()
	if r.owner.pending[conn] == r {
		delete(r.owner.pending, conn)
		r.removePendingCount()
	}
	r.owner.mu.Unlock()
}

func (r *stream) addPendingCount() { r.mu.Lock(); r.pending++; r.mu.Unlock(); r.notify() }
func (r *stream) removePendingCount() {
	r.mu.Lock()
	if r.pending > 0 {
		r.pending--
	}
	r.mu.Unlock()
	r.notify()
}

// Keep enrollment and delivery mutually exclusive for a whole access unit.
// A PLAY between fragments of a large IDR must not receive its tail.
func (r *stream) addViewer(session *gortsplib.ServerSession) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired || r.stream == nil || session.Stream() != r.stream {
		return false
	}
	r.pending--
	r.viewers[session] = nil
	r.waiting++
	return true
}

func (r *stream) activateViewer(session *gortsplib.ServerSession) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if viewer, ok := r.viewers[session]; ok && viewer == nil {
		r.viewers[session] = newTarget(session, session.Medias())
		if input := r.currentInput(); input != nil {
			input.RequestKeyframe()
		}
	}
}

func (r *stream) removeViewer(session *gortsplib.ServerSession, paused bool) {
	r.mu.Lock()
	if viewer, ok := r.viewers[session]; ok {
		if viewer == nil || !viewer.started {
			r.waiting--
		}
		delete(r.viewers, session)
	}
	if paused {
		r.pending++
	}
	r.mu.Unlock()
	r.notify()
}

func (r *stream) write(broadcast *target, encoder *packetizer, params parameters, u *media.AccessUnit) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired {
		return errRouteRetired
	}
	if r.waiting > 0 && u.IsVideo() && u.Random {
		for _, viewer := range r.viewers {
			if viewer != nil && !viewer.started {
				viewer.started = true
				r.waiting--
			}
		}
	}
	if len(r.viewers) == r.waiting {
		return nil // avoid packetizing during idle grace and initial keyframe wait
	}
	packets, err := encoder.encode(params, u)
	if err != nil {
		return err
	}
	if r.waiting == 0 {
		return broadcast.write(packets)
	}
	// Unicast only while late joiners must skip packets. In steady state
	// ServerStream marshals each packet once for all readers, including IDRs.
	for session, viewer := range r.viewers {
		if viewer == nil || !viewer.started {
			continue
		}
		if err := viewer.write(packets); err != nil {
			delete(r.viewers, session)
			session.Close()
		}
	}
	return nil
}

func (r *stream) ensure() (*gortsplib.ServerStream, error) {
	r.mu.Lock()
	if r.retired {
		r.mu.Unlock()
		return nil, errRouteRetired
	}
	if r.stream != nil {
		ready := r.stream
		r.mu.Unlock()
		return ready, nil
	}
	ready := r.ready
	if ready == nil {
		ready = make(chan struct{})
		ctx, cancel := context.WithCancel(r.owner.ctx)
		r.ready, r.worker, r.done = ready, cancel, make(chan struct{})
		r.inputSwitch = make(chan inputSwitch)
		r.startErr = nil
		go r.run(ctx, cancel, ready, r.done, r.inputSwitch)
	}
	r.mu.Unlock()
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	select {
	case <-ready:
	case <-timer.C:
		return nil, errors.New("keyframe timeout")
	case <-r.owner.ctx.Done():
		return nil, r.owner.ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired {
		return nil, errRouteRetired
	}
	if r.stream == nil {
		if r.startErr != nil {
			return nil, r.startErr
		}
		return nil, errors.New("RTSP stream stopped")
	}
	return r.stream, nil
}

func (r *stream) run(ctx context.Context, cancel context.CancelFunc, ready, done chan struct{}, requests <-chan inputSwitch) {
	var serverStream *gortsplib.ServerStream
	var broadcast *target
	var encoder packetizer
	var params parameters
	var startErr error
	defer func() {
		cancel()
		r.mu.Lock()
		r.stream = nil
		clear(r.viewers)
		r.waiting = 0
		if serverStream == nil {
			if startErr == nil {
				startErr = errors.New("no decodable RTSP random access frame")
			}
			r.startErr = startErr
			close(ready)
		}
		r.ready, r.worker, r.inputSwitch = nil, nil, nil
		r.mu.Unlock()
		if serverStream != nil {
			serverStream.Close()
		}
		close(done)
	}()
	input := r.currentInput()
	sub, ok := input.SubscribeUnits(ctx)
	if !ok {
		startErr = errors.New("source session limit reached")
		return
	}
	defer func() { sub.Stop() }()
	var idle *time.Timer
	var idleC <-chan time.Time
	recovering := true
	var lastTimestamp, timestampOffset int64
	var lastArrival time.Time
	adjustClock := false
	for {
		r.mu.Lock()
		unused := r.pending == 0 && len(r.viewers) == 0
		r.mu.Unlock()
		if unused && idle == nil {
			idle = time.NewTimer(idleGrace)
			idleC = idle.C
		} else if !unused && idle != nil {
			idle.Stop()
			idle, idleC = nil, nil
		}
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			sub.Stop()
			r.setInput(request.input)
			sub = request.subscriber
			sub.Start()
			recovering = true
			adjustClock = serverStream != nil
			request.input.RequestKeyframe()
			close(request.applied)
			continue
		case <-r.changed:
			if idle != nil {
				idle.Reset(idleGrace)
			}
			continue
		case <-idleC:
			return
		case frame, open := <-sub.C:
			if !open {
				return
			}
			u := frame.Unit
			expired := frame.Expired()
			// SubscribeUnits supplies immutable AU data, independent of the
			// reference-counted PS payload in the other fanout branch.
			frame.Release()
			if expired || frame.Discontinuity || frame.RecoveryRequired {
				if !recovering && (expired || !frame.Random) {
					if input := r.currentInput(); input != nil {
						input.RequestKeyframe()
					}
				}
				recovering = true
			}
			if expired || u == nil {
				continue
			}
			if u.IsVideo() && u.Random {
				next, valid := readParameters(r.currentInput(), u)
				if !valid {
					if input := r.currentInput(); input != nil {
						input.RequestKeyframe()
					}
					recovering = true
					continue
				}
				if serverStream == nil {
					if startErr = encoder.init(next); startErr != nil {
						return
					}
					serverStream, startErr = r.initialize(next)
					if startErr != nil {
						return
					}
					broadcast = newTarget(serverStream, serverStream.Desc.Medias)
					r.mu.Lock()
					r.stream = serverStream
					r.mu.Unlock()
					close(ready)
				} else if params.tracks != next.tracks {
					return // clients must negotiate the new tracks with SETUP
				} else if !sameParameters(params, next) {
					// Keep encoder sequence numbers across in-band SPS changes.
					reload(serverStream, next)
				}
				params, recovering = next, false
			}
			if recovering {
				continue
			}
			if adjustClock {
				// A replacement can have an independent time origin. Translate
				// both tracks together and retain the presentation order of B frames.
				gap := max(1, u.Received.Sub(lastArrival).Milliseconds())
				if u.Received.IsZero() || lastArrival.IsZero() {
					gap = 1
				}
				timestampOffset = lastTimestamp + gap*90 - min(u.PTS90k, u.DTS90k)
				adjustClock = false
			}
			if timestampOffset != 0 {
				adjusted := *u
				adjusted.PTS90k += timestampOffset
				adjusted.DTS90k += timestampOffset
				u = &adjusted
			}
			lastTimestamp = max(lastTimestamp, u.PTS90k, u.DTS90k)
			lastArrival = u.Received
			if err := r.write(broadcast, &encoder, params, u); err != nil {
				return
			}
		}
	}
}

func (r *stream) initialize(p parameters) (*gortsplib.ServerStream, error) {
	server, err := r.owner.currentServer()
	if err != nil {
		return nil, err
	}
	s := &gortsplib.ServerStream{Server: server, Desc: p.description()}
	if err := s.Initialize(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) currentServer() (*gortsplib.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server == nil {
		return nil, errors.New("RTSP listener stopped")
	}
	return s.server, nil
}

func (r *stream) retire() <-chan struct{} {
	r.mu.Lock()
	r.retired = true
	cancel, done := r.worker, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return done
}

func (r *stream) close() {
	if done := r.retire(); done != nil {
		<-done
	}
}

func reload(s *gortsplib.ServerStream, p parameters) {
	switch f := s.Desc.Medias[0].Formats[0].(type) {
	case *format.H264:
		f.SPS, f.PPS = p.sps, p.pps
	case *format.H265:
		f.VPS, f.SPS, f.PPS = p.vps, p.sps, p.pps
	}
	s.ReloadDesc()
}
