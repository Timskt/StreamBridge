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
}

type inputSwitch struct {
	input      *media.Fanout
	subscriber media.Subscriber
	accepted   chan bool
}

func newStream(owner *Server, path string, route Route) *stream {
	r := &stream{owner: owner, path: path, route: route,
		viewers: make(map[*gortsplib.ServerSession]*target), changed: make(chan struct{}, 1), inputSwitch: make(chan inputSwitch)}
	r.input.Store(route.Input)
	return r
}

func (r *stream) currentInput() *media.Fanout { return r.input.Load() }

// replaceInput keeps the RTSP ServerStream and all viewer sessions alive while
// moving the reader to a new fanout. The worker performs the swap between
// access units and waits for the next random-access unit before writing again.
func (r *stream) replaceInput(input *media.Fanout) error {
	if input == nil {
		return errors.New("RTSP output is missing its source")
	}
	for {
		r.mu.Lock()
		if r.currentInput() == input {
			r.mu.Unlock()
			return nil
		}
		worker, done := r.worker, r.done
		if worker == nil {
			r.input.Store(input)
			r.mu.Unlock()
			return nil
		}
		r.mu.Unlock()
		subscriber, ok := input.ReserveUnits(r.owner.ctx)
		if !ok {
			return errors.New("RTSP output cannot reserve the replacement source session")
		}
		req := inputSwitch{input: input, subscriber: subscriber, accepted: make(chan bool, 1)}
		select {
		case r.inputSwitch <- req:
		case <-done:
			subscriber.Stop()
			continue
		case <-r.owner.ctx.Done():
			subscriber.Stop()
			return r.owner.ctx.Err()
		}
		select {
		case accepted := <-req.accepted:
			if !accepted {
				subscriber.Stop()
				return errors.New("RTSP output stopped before changing source")
			}
			return nil
		case <-done:
			subscriber.Stop()
			continue
		case <-r.owner.ctx.Done():
			subscriber.Stop()
			return r.owner.ctx.Err()
		}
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
	if r.stream == nil || session.Stream() != r.stream {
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
		r.startErr = nil
		go r.run(ctx, ready, r.done)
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
	if r.stream == nil {
		if r.startErr != nil {
			return nil, r.startErr
		}
		return nil, errors.New("RTSP stream stopped")
	}
	return r.stream, nil
}

func (r *stream) run(ctx context.Context, ready, done chan struct{}) {
	var serverStream *gortsplib.ServerStream
	var broadcast *target
	var encoder packetizer
	var params parameters
	var startErr error
	defer func() {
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
		r.ready, r.worker = nil, nil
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
	defer sub.Stop()
	var idle *time.Timer
	var idleC <-chan time.Time
	recovering := true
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
		case request := <-r.inputSwitch:
			if request.subscriber.C == nil {
				request.accepted <- false
				continue
			}
			sub.Stop()
			r.setInput(request.input)
			sub = request.subscriber
			sub.Start()
			recovering = true
			request.input.RequestKeyframe()
			request.accepted <- true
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

func (r *stream) close() {
	r.mu.Lock()
	cancel, done := r.worker, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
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
