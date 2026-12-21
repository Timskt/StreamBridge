package rtspout

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"streambridge/internal/media"
)

const idleGrace = 10 * time.Second

type stream struct {
	owner                  *Server
	path                   string
	route                  Route
	mu                     sync.Mutex
	ready                  chan struct{}
	startErr               error
	worker                 context.CancelFunc
	done                   chan struct{}
	stream                 *gortsplib.ServerStream
	videoMedia, audioMedia *description.Media
	config                 parameters
	packetizer             *packetizer
	viewers, pending       int
	changed                chan struct{}
	needKeyframe           atomic.Bool
}

func newStream(owner *Server, path string, route Route) *stream {
	return &stream{owner: owner, path: path, route: route, changed: make(chan struct{}, 1)}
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
func (r *stream) addViewer() {
	r.mu.Lock()
	r.viewers++
	r.mu.Unlock()
	r.needKeyframe.Store(true)
	r.route.Input.RequestKeyframe()
	r.notify()
}
func (r *stream) removeViewer() {
	r.mu.Lock()
	if r.viewers > 0 {
		r.viewers--
	}
	r.mu.Unlock()
	r.notify()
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
		go r.run(ctx, ready)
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

func (r *stream) run(ctx context.Context, ready chan struct{}) {
	var sub media.Subscriber
	started := false
	signalled := false
	defer func() {
		if sub.Stop != nil {
			sub.Stop()
		}
		r.mu.Lock()
		serverStream := r.stream
		r.stream = nil
		r.videoMedia, r.audioMedia = nil, nil
		r.config = parameters{}
		r.packetizer = nil
		if r.ready == ready {
			r.ready = nil
			r.worker = nil
		}
		r.mu.Unlock()
		if serverStream != nil {
			serverStream.Close()
		}
		if !started {
			r.mu.Lock()
			r.startErr = errors.New("no decodable RTSP random access frame")
			r.mu.Unlock()
		}
		if !signalled {
			close(ready)
		}
		r.mu.Lock()
		done := r.done
		r.done = nil
		r.mu.Unlock()
		if done != nil {
			close(done)
		}
	}()
	var ok bool
	sub, ok = r.route.Input.SubscribeUnits(ctx)
	if !ok {
		r.mu.Lock()
		r.startErr = errors.New("source session limit reached")
		r.mu.Unlock()
		return
	}
	var idle *time.Timer
	var idleC <-chan time.Time
	for {
		r.mu.Lock()
		unused := r.pending+r.viewers == 0
		r.mu.Unlock()
		if unused {
			if idle == nil {
				idle = time.NewTimer(idleGrace)
				idleC = idle.C
			} else {
				select {
				case <-r.changed:
					idle.Reset(idleGrace)
					continue
				default:
				}
			}
		} else if idle != nil {
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle = nil
			idleC = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-r.changed:
			continue
		case <-idleC:
			return
		case frame, open := <-sub.C:
			if !open {
				return
			}
			if frame.Expired() {
				frame.Release()
				r.needKeyframe.Store(true)
				r.route.Input.RequestKeyframe()
				continue
			}
			if frame.Unit == nil {
				frame.Release()
				continue
			}
			u := frame.Unit
			if frame.Discontinuity || frame.RecoveryRequired {
				r.needKeyframe.Store(true)
			}
			if !u.IsVideo() && r.serverStream() == nil {
				frame.Release()
				continue
			}
			if u.IsVideo() && r.serverStream() == nil {
				p, valid := readParameters(r.route.Input, u)
				if !valid || !u.Random {
					frame.Release()
					continue
				}
				server, err := r.owner.currentServer()
				if err != nil {
					frame.Release()
					return
				}
				desc := p.description()
				serverStream := &gortsplib.ServerStream{Server: server, Desc: desc}
				if err = serverStream.Initialize(); err != nil {
					frame.Release()
					return
				}
				e := new(packetizer)
				if err = e.init(p); err != nil {
					serverStream.Close()
					frame.Release()
					return
				}
				var videoMedia, audioMedia *description.Media
				for _, m := range desc.Medias {
					if m.Type == description.MediaTypeVideo {
						videoMedia = m
					} else {
						audioMedia = m
					}
				}
				r.mu.Lock()
				r.stream = serverStream
				r.videoMedia = videoMedia
				r.audioMedia = audioMedia
				r.config = p
				r.packetizer = e
				r.mu.Unlock()
				started = true
				close(ready)
				signalled = true
			}
			if u.IsVideo() && u.Random && r.needKeyframe.Swap(false) { /* request satisfied */
			}
			if r.needKeyframe.Load() && !u.Random {
				frame.Release()
				continue
			}
			if u.IsVideo() && u.Random {
				r.needKeyframe.Store(false)
			}
			r.mu.Lock()
			e, p := r.packetizer, r.config
			r.mu.Unlock()
			if e == nil {
				frame.Release()
				continue
			}
			if u.IsVideo() {
				if next, valid := readParameters(r.route.Input, u); valid && !sameParameters(p, next) {
					if p.video != next.video || p.audio != next.audio || p.rate != next.rate || p.channels != next.channels {
						frame.Release()
						return
					}
					if !u.Random {
						r.needKeyframe.Store(true)
						frame.Release()
						continue
					}
					if err := reload(r.serverStream(), next); err != nil {
						frame.Release()
						return
					}
					if err := e.init(next); err != nil {
						frame.Release()
						return
					}
					r.mu.Lock()
					r.config = next
					r.mu.Unlock()
					p = next
				}
			}
			packets, err := e.encode(p, u)
			if err != nil {
				frame.Release()
				return
			}
			for _, packet := range packets.packets {
				ss := r.serverStream()
				if ss == nil {
					frame.Release()
					return
				}
				r.mu.Lock()
				m := r.videoMedia
				if u.IsAudio() {
					m = r.audioMedia
				}
				r.mu.Unlock()
				if m == nil {
					continue
				}
				if err := ss.WritePacketRTPWithNTP(m, packet, packets.ntp); err != nil {
					frame.Release()
					return
				}
			}
			frame.Release()
		}
	}
}

func (r *stream) serverStream() *gortsplib.ServerStream {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stream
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

func reload(s *gortsplib.ServerStream, p parameters) error {
	for _, m := range s.Desc.Medias {
		if m.Type == description.MediaTypeVideo {
			if p.video == media.CodecH264 {
				f := m.Formats[0].(*format.H264)
				f.SPS = p.sps
				f.PPS = p.pps
			} else {
				f := m.Formats[0].(*format.H265)
				f.VPS = p.vps
				f.SPS = p.sps
				f.PPS = p.pps
			}
		}
	}
	s.ReloadDesc()
	return nil
}
