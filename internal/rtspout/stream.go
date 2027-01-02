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
	owner        *Server
	path         string
	route        Route
	input        atomic.Pointer[media.Fanout]
	mu           sync.Mutex
	ready        chan struct{}
	startErr     error
	worker       context.CancelFunc
	done         chan struct{}
	idleClosing  bool
	stream       *gortsplib.ServerStream
	private      *privateRoute
	viewers      map[*gortsplib.ServerSession]*target
	videoViewers int // PLAY accepted and first video keyframe available
	delivery     media.PublicationGuard
	pending      int // DESCRIBE, SETUP or PAUSE
	waiting      int // PLAY in progress or awaiting a keyframe
	changed      chan struct{}
	inputSwitch  chan inputSwitch
	retired      bool
}

type inputSwitch struct {
	input      *media.Fanout
	subscriber media.Subscriber
	applied    chan struct{}
}

func newStream(owner *Server, path string, route Route) *stream {
	r := &stream{owner: owner, path: path, route: Route{Config: route.Config}}
	if route.Input.HasViewerFactory() {
		r.private, r.worker = newPrivateRoute(owner.ctx, route.Input.ViewerVideo(), route.Input.ViewerAudio())
	} else {
		r.viewers = make(map[*gortsplib.ServerSession]*target)
		r.changed = make(chan struct{}, 1)
	}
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
		if r.private != nil || input.HasViewerFactory() {
			// A viewer clock owns a separate transport subscription. It cannot
			// be replaced by a shared broadcast or inherited by another source.
			r.mu.Unlock()
			return false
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

func (r *stream) addPendingCount() {
	r.mu.Lock()
	r.pending++
	r.mu.Unlock()
	r.notify()
}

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
func (r *stream) addViewer(session *gortsplib.ServerSession, state *serverSession) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired || r.stream == nil || session.Stream() != r.stream {
		return false
	}
	if r.private != nil {
		if !r.reservePrivate(session, state) {
			return false
		}
	} else {
		r.viewers[session] = nil
		r.waiting++
	}
	r.pending--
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
		r.removeViewerLocked(session, viewer)
	}
	if paused {
		r.pending++
	}
	r.mu.Unlock()
	r.notify()
}

func (r *stream) removeViewerLocked(session *gortsplib.ServerSession, viewer *target) {
	delete(r.viewers, session)
	if viewer == nil || !viewer.started {
		r.waiting--
	} else if viewer.video != nil {
		r.videoViewers--
		if r.videoViewers == 0 {
			r.delivery.EndDelivery()
			r.delivery = media.PublicationGuard{}
		}
	}
}

func (r *stream) write(broadcast *target, encoder *packetizer, params parameters, u *media.AccessUnit, guard media.PublicationGuard) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired {
		return errRouteRetired
	}
	if !guard.Current() {
		return media.ErrPublicationSuperseded
	}
	if r.waiting > 0 && u.IsVideo() && u.Random {
		for _, viewer := range r.viewers {
			if viewer != nil && !viewer.started {
				viewer.started = true
				r.waiting--
				if viewer.video != nil {
					r.videoViewers++
				}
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
		if err := broadcast.write(packets, guard); err != nil {
			return err
		}
	} else {
		// Unicast only while late joiners must skip packets. In steady state
		// ServerStream marshals each packet once for all readers, including IDRs.
		for session, viewer := range r.viewers {
			if viewer == nil || !viewer.started {
				continue
			}
			if err := viewer.write(packets, guard); err != nil {
				if errors.Is(err, media.ErrPublicationSuperseded) {
					return err
				}
				r.removeViewerLocked(session, viewer)
				session.Close()
			}
		}
	}
	if r.videoViewers > 0 && u.IsVideo() && len(packets.packets) > 0 {
		r.delivery = guard
		guard.VideoDelivered(media.DeliveryTarget{Protocol: "rtsp", ID: r.path})
	}
	return nil
}

func (r *stream) ensure() (*gortsplib.ServerStream, error) {
	if r.private != nil {
		return r.ensurePrivate()
	}
	r.mu.Lock()
	for r.idleClosing && !r.retired {
		// If the timer won before this request acquired its lease, wait for
		// the old worker to release its subscription before starting a new one.
		done := r.done
		r.mu.Unlock()
		<-done
		r.mu.Lock()
	}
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
		r.waiting, r.videoViewers = 0, 0
		r.delivery = media.PublicationGuard{}
		if serverStream == nil {
			if startErr == nil {
				startErr = errors.New("no decodable RTSP random access frame")
			}
			r.startErr = startErr
			close(ready)
		}
		r.ready, r.worker, r.inputSwitch = nil, nil, nil
		r.idleClosing = false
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
	defer func() {
		if idle != nil {
			idle.Stop()
		}
	}()
	var gate media.UnitGate
	var clock media.PublicationClock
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
			gate = media.UnitGate{}
			adjustClock = serverStream != nil
			close(request.applied)
			continue
		case <-r.changed:
			if idle != nil {
				idle.Reset(idleGrace)
			}
			continue
		case <-idleC:
			r.mu.Lock()
			closing := r.pending == 0 && len(r.viewers) == 0
			r.idleClosing = closing
			r.mu.Unlock()
			if closing {
				return
			}
			idle, idleC = nil, nil
		case frame, open := <-sub.C:
			if !open {
				return
			}
			// Preserve this AU header before returning the bounded metadata ref.
			// Its NALU/payload storage remains immutable and shared.
			u := *frame.Unit
			frame.Unit = &u
			frame.Release()
			if !gate.Accept(sub, frame) {
				continue
			}
			if u.IsVideo() && u.Random {
				next, valid := readParameters(r.currentInput(), &u)
				if !valid {
					gate = media.UnitGate{}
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
				params = next
			}
			guard := sub.PublicationGuard(ctx, frame)
			if !guard.Current() {
				continue
			}
			adjusted, send := clock.Adjust(u, adjustClock)
			if !send {
				continue
			}
			adjustClock = false
			if err := r.write(broadcast, &encoder, params, &adjusted, guard); errors.Is(err, media.ErrPublicationSuperseded) {
				gate = media.UnitGate{}
				adjustClock = true
			} else if err != nil {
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
	return initializeStream(server, p)
}

func initializeStream(server *gortsplib.Server, p parameters) (*gortsplib.ServerStream, error) {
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
	if r.private != nil {
		// retire prevents further initialization or admission under r.mu.
		r.private.readers.Wait()
		if r.stream != nil {
			r.stream.Close()
		}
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
