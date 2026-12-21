package gb28181

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

type outputSession struct {
	callID             string
	firstVideo         status.Instant
	lastVideo          status.Instant
	maxVideoGapMS      atomic.Int64
	target             *targetState
	subscriber         media.Subscriber
	allocator          *PortAllocator
	localPort          int
	tcpRemote          *net.TCPAddr
	writer             *RTPWriter
	waitingForKeyframe bool
	logger             *slog.Logger
	ctx                context.Context
	cancelOnce         sync.Once
	cancel             context.CancelFunc
	onClose            func()
}

func (a *PortAllocator) listenRTP(ip net.IP) (*net.UDPConn, error) {
	// The allocator only tracks our own sessions. Another process may
	// already own a candidate port. Hold busy slots until this scan ends.
	var bindErr error
	for {
		port, err := a.Allocate()
		if err != nil {
			return nil, errors.Join(err, bindErr)
		}
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: port})
		if err == nil {
			return conn, nil
		}
		defer a.Release(port)
		bindErr = fmt.Errorf("listen RTP port %d: %w", port, err)
		const wsaAddrInUse = syscall.Errno(10048)
		if !errors.Is(err, syscall.EADDRINUSE) && !(runtime.GOOS == "windows" && errors.Is(err, wsaAddrInUse)) {
			return nil, bindErr
		}
	}
}

func newOutputSession(ctx context.Context, callID string, target *targetState, offer Offer, allocator *PortAllocator, listenIP string, advertisedIP string, logger *slog.Logger) (*outputSession, []byte, error) {
	remoteIP := net.ParseIP(offer.RemoteIP)
	if remoteIP == nil || target.serverHost != "" && !target.acceptsMedia(remoteIP) {
		return nil, nil, fmt.Errorf("remote RTP address is not in the configured platform address set")
	}
	ssrc := offer.SSRC
	if ssrc == 0 {
		ssrc = 1
	}
	session := &outputSession{
		callID: callID, target: target, allocator: allocator, logger: logger,
		waitingForKeyframe: target.cfg.StreamMode != "main",
	}
	if offer.TCP {
		session.tcpRemote = &net.TCPAddr{IP: remoteIP, Port: offer.RemotePort}
		session.writer = &RTPWriter{payloadType: offer.PayloadType, ssrc: ssrc}
	} else {
		conn, err := allocator.listenRTP(net.ParseIP(listenIP))
		if err != nil {
			return nil, nil, err
		}
		session.localPort = conn.LocalAddr().(*net.UDPAddr).Port
		remote := &net.UDPAddr{IP: remoteIP, Port: offer.RemotePort}
		session.writer = NewRTPWriter(conn, remote, offer.PayloadType, ssrc)
	}
	session.ctx, session.cancel = context.WithCancel(ctx)
	var ok bool
	session.subscriber, ok = target.fanout.Reserve(session.ctx)
	if !ok {
		session.close()
		return nil, nil, fmt.Errorf("source media session limit reached")
	}
	if !offer.TCP {
		session.subscriber.Start()
	}
	answer := offer.answer(target.cfg.DeviceID, advertisedIP, session.localPort)
	return session, answer, nil
}

func (s *outputSession) runTCP(acked <-chan struct{}, listenIP string) {
	defer s.close()
	select {
	case <-s.ctx.Done():
		return
	case <-acked:
	}
	s.subscriber.Start()
	dialer := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(listenIP)},
		Timeout:   5 * time.Second,
	}
	conn, err := dialer.DialContext(s.ctx, "tcp4", s.tcpRemote.String())
	if err != nil {
		if s.ctx.Err() == nil {
			s.log("TCP media connection failed", "error", err)
		}
		return
	}
	// A receiver may close the TCP stream without sending SIP BYE. Observe
	// EOF even if the camera is reconnecting and there are no frames to send.
	context.AfterFunc(s.ctx, func() { conn.Close() })
	s.writer.tcp = conn
	if s.logger != nil {
		s.logger.Info("TCP media connected", "target", s.target.cfg.ID, "call_id", s.callID)
	}
	var reader sync.WaitGroup
	reader.Go(func() {
		_, err := io.Copy(io.Discard, conn)
		if s.ctx.Err() == nil {
			if err != nil {
				s.log("TCP media read failed", "error", err)
			} else if s.logger != nil {
				s.logger.Info("TCP media receiver closed connection", "target", s.target.cfg.ID, "call_id", s.callID)
			}
		}
		s.close()
	})
	s.run()
	reader.Wait()
}

func (s *outputSession) run() {
	defer s.close()
	for {
		select {
		case <-s.ctx.Done():
			return
		case unit, ok := <-s.subscriber.C:
			if !ok || s.ctx.Err() != nil {
				return
			}
			if unit.Expired() {
				s.waitingForKeyframe = true
				continue
			}
			if unit.Discontinuity {
				s.waitingForKeyframe = unit.RecoveryRequired || s.target.cfg.StreamMode != "main"
			}
			if s.waitingForKeyframe && !unit.Random {
				continue
			}
			if unit.Random {
				s.waitingForKeyframe = false
			}
			if err := s.writer.Write(unit.Timestamp90k, unit.Payload, unit.Marker); err != nil {
				if s.ctx.Err() == nil {
					s.log("RTP send failed", "error", err)
				}
				return
			}
			s.target.bytesSent.Add(uint64(len(unit.Payload)))
			if unit.Marker {
				s.target.lastPTS.Store(unit.Timestamp90k)
				now := time.Now()
				s.recordVideo(now)
				s.target.lastVideoSent.Store(now)
				s.target.videoFrames.Add(1)
			}
		}
	}
}

// The session writer is the sole producer. Measure gaps even when a pause
// has already ended by the time the next diagnostics sample is collected.
func (s *outputSession) recordVideo(now time.Time) {
	if last := s.lastVideo.Load(); last.IsZero() {
		s.firstVideo.Store(now)
	} else if gap := now.Sub(last).Milliseconds(); gap > s.maxVideoGapMS.Load() {
		s.maxVideoGapMS.Store(gap)
	}
	s.lastVideo.Store(now)
}

func (s *outputSession) close() {
	s.cancelOnce.Do(func() {
		s.cancel()
		if s.subscriber.Stop != nil {
			s.subscriber.Stop()
		}
		if s.writer.conn != nil {
			_ = s.writer.conn.Close()
			s.allocator.Release(s.localPort)
		}
		if s.onClose != nil {
			s.onClose()
		}
	})
}

func (s *outputSession) log(message string, args ...any) {
	if s.logger != nil {
		s.logger.Warn(message, append([]any{"target", s.target.cfg.ID, "call_id", s.callID}, args...)...)
	}
}
