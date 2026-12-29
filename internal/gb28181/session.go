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
	channelID          string
	playback           *playbackCall
	firstVideo         status.Instant
	lastVideo          status.Instant
	maxVideoGapMS      atomic.Int64
	target             *targetState
	subscriber         media.Subscriber
	inputMu            sync.Mutex
	inputActive        bool
	inputChanged       bool
	closeReason        string
	allocator          *PortAllocator
	localPort          int
	tcpRemote          *net.TCPAddr
	writer             *RTPWriter
	writeMu            sync.Mutex
	waitingForKeyframe bool
	alignInputClock    bool
	clockStarted       bool
	lastMediaTime      uint32
	clockOffset        int64
	logger             *slog.Logger
	ctx                context.Context
	closeOnce          sync.Once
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
	return newChannelOutputSession(ctx, callID, target, "", offer, allocator, listenIP, advertisedIP, logger)
}

func newChannelOutputSession(ctx context.Context, callID string, target *targetState, channelID string, offer Offer, allocator *PortAllocator, listenIP string, advertisedIP string, logger *slog.Logger) (*outputSession, []byte, error) {
	fanout, deviceID := target.fanout, target.cfg.DeviceID
	if channelID != "" {
		fanout, deviceID = channelFanout(target.channels, channelID), channelID
	}
	if fanout == nil {
		return nil, nil, fmt.Errorf("channel media unavailable")
	}
	remoteIP := net.ParseIP(offer.RemoteIP)
	if remoteIP == nil || target.serverHost != "" && !target.acceptsMedia(remoteIP) {
		return nil, nil, fmt.Errorf("remote RTP address is not in the configured platform address set")
	}
	ssrc := offer.SSRC
	if ssrc == 0 {
		ssrc = 1
	}
	session := &outputSession{
		callID: safeSIPIdentifier(callID), channelID: channelID, target: target, allocator: allocator, logger: logger,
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
	session.subscriber, ok = fanout.Reserve(session.ctx)
	if !ok {
		session.close()
		return nil, nil, fmt.Errorf("source media session limit reached")
	}
	if !offer.TCP {
		session.subscriber.Start()
		session.inputActive = true
	}
	answer := offer.answer(deviceID, advertisedIP, session.localPort)
	return session, answer, nil
}

// replaceInput moves an established dialog to a new output branch while
// preserving its RTP writer, SSRC and SIP dialog. The caller reserves the new
// subscription first, or closes the dialog when the new branch is full.
func (s *outputSession) replaceInput(next media.Subscriber) bool {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if s.ctx.Err() != nil || s.subscriber.C == next.C {
		return false
	}
	previous := s.subscriber
	if s.inputActive {
		next.Start()
	}
	// The writer may be blocked on one frame already claimed from previous.
	// Drop the rest now and let the writer align the new branch when it resumes.
	s.subscriber = next
	s.inputChanged = true
	if previous.Stop != nil {
		previous.Stop()
	}
	if s.playback != nil {
		s.playback.replaceQueue(next.QueueMonitor())
	}
	return true
}

func (s *outputSession) currentInput() media.Subscriber {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	return s.subscriber
}

func (s *outputSession) isCurrentInput(sub media.Subscriber) bool {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	return s.subscriber.C == sub.C
}

func (s *outputSession) startInput() {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if !s.inputActive && s.ctx.Err() == nil {
		s.subscriber.Start()
		s.inputActive = true
	}
}

func (s *outputSession) runTCP(acked <-chan struct{}, listenIP string) {
	defer s.close()
	select {
	case <-s.ctx.Done():
		return
	case <-acked:
	}
	s.startInput()
	dialer := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(listenIP)},
		Timeout:   5 * time.Second,
	}
	conn, err := dialer.DialContext(s.ctx, "tcp4", s.tcpRemote.String())
	if err != nil {
		if s.ctx.Err() == nil {
			s.target.mediaErrors.Add(1)
			reason := dialFailure(err)
			s.closeWithReason(reason)
			s.log("TCP media connection failed", "reason", reason, "error", err)
		}
		return
	}
	s.serveTCP(conn)
}

// Classify local routing problems separately from a platform failing to
// listen. Keep addresses and the original OS error out of the timeline.
func dialFailure(err error) string {
	var op *net.OpError
	if errors.As(err, &op) && op.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return "tcp_dial_timeout"
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return "tcp_dial"
	}
	// Windows returns native Winsock numbers from ConnectEx.
	switch {
	case errno == syscall.EADDRNOTAVAIL || runtime.GOOS == "windows" && errno == 10049:
		return "tcp_dial_bind"
	case errno == syscall.ENETUNREACH || errno == syscall.EHOSTUNREACH || runtime.GOOS == "windows" && (errno == 10051 || errno == 10065):
		return "tcp_dial_route"
	case errno == syscall.ECONNREFUSED || runtime.GOOS == "windows" && errno == 10061:
		return "tcp_dial_refused"
	default:
		return "tcp_dial"
	}
}

func (s *outputSession) serveTCP(conn net.Conn) {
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
				s.closeWithReason("tcp_read")
				s.log("TCP media read failed", "error", err)
			} else {
				s.closeWithReason("peer_closed")
				if s.logger != nil {
					s.logger.Info("TCP media receiver closed connection", "target", s.target.cfg.ID, "call_id", s.callID)
				}
			}
		}
		s.close()
	})
	s.run()
	reader.Wait()
}

func (s *outputSession) run() {
	defer s.close()
	if s.playback != nil {
		s.writeMu.Lock()
		s.inputMu.Lock()
		wait := s.waitingForKeyframe || s.inputChanged
		s.inputMu.Unlock()
		s.playback.ready(wait)
		s.writeMu.Unlock()
	}
	for s.ctx.Err() == nil {
		sub := s.currentInput()
		if sub.C == nil {
			return
		}
		for unit := range sub.Frames(s.ctx) {
			if err := s.writeInputFrame(sub, unit); err != nil {
				if err == errSessionInputChanged {
					break
				}
				if s.ctx.Err() == nil {
					s.target.mediaErrors.Add(1)
					reason := "rtp_write"
					if e, ok := err.(net.Error); s.writer.tcp != nil && ok && e.Timeout() {
						reason = "tcp_timeout"
					}
					s.closeWithReason(reason)
					s.log("RTP send failed", "error", err)
				}
				return
			}
		}
		if s.isCurrentInput(sub) {
			return // subscription ended without a replacement
		}
	}
}

// The receiver can close as soon as the last packet reaches it, before
// Write returns. Commit a successful write before sealing its timeline.
func (s *outputSession) writeFrame(unit media.PSFrame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.writeFrameLocked(unit)
}

var errSessionInputChanged = errors.New("session media input changed")

func (s *outputSession) writeInputFrame(sub media.Subscriber, unit media.PSFrame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.inputMu.Lock()
	if s.subscriber.C != sub.C {
		s.inputMu.Unlock()
		return errSessionInputChanged
	}
	if s.inputChanged {
		s.inputChanged = false
		s.waitingForKeyframe = true
		s.alignInputClock = true
	}
	s.inputMu.Unlock()
	if unit.Discontinuity && (unit.RecoveryRequired || s.target.cfg.StreamMode != "main") {
		s.waitingForKeyframe = true
	}
	skipped := s.waitingForKeyframe && !unit.Random
	if s.playback != nil {
		s.playback.beforeWrite(unit, skipped)
	}
	if skipped {
		return nil
	}
	s.waitingForKeyframe = false
	return s.writeFrameLocked(unit)
}

func (s *outputSession) writeFrameLocked(unit media.PSFrame) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.alignInputClock {
		s.alignInputClock = false
		s.clockOffset = 0
		// Compare in RTP's clock domain so a normal rollover needs no offset.
		// Use the new decode clock and translate both tracks by the same amount.
		if step := int64(int32(unit.DecodeTime90k - s.lastMediaTime)); s.clockStarted && step <= 0 {
			s.clockOffset = 90 - step
		}
	}
	if err := unit.WriteWithTimestampOffset(s.clockOffset, s.writer.Write); err != nil {
		var networkError net.Error
		if s.playback != nil && s.writer.tcp != nil && s.ctx.Err() == nil &&
			(errors.As(err, &networkError) || errors.Is(err, io.ErrShortWrite)) {
			s.playback.writeFailure(s.writer, unit)
		}
		return err
	}
	unit.Timestamp90k += uint32(s.clockOffset)
	unit.DecodeTime90k += uint32(s.clockOffset)
	if !s.clockStarted || int32(unit.Timestamp90k-s.lastMediaTime) > 0 {
		s.lastMediaTime = unit.Timestamp90k
	}
	if int32(unit.DecodeTime90k-s.lastMediaTime) > 0 {
		s.lastMediaTime = unit.DecodeTime90k
	}
	s.clockStarted = true
	now := time.Now()
	if s.playback != nil {
		s.playback.sent(unit, now)
	}
	s.target.bytesSent.Add(uint64(len(unit.Payload)))
	if unit.Marker {
		s.target.lastPTS.Store(unit.Timestamp90k)
		s.recordVideo(now)
		s.target.lastVideoSent.Store(now)
		s.target.videoFrames.Add(1)
	}
	return nil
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
	s.closeWithReason("stopped")
}

// requestClose cancels media without waiting for the frame writer. In
// particular, a reload can call this while holding the SIP route lock.
func (s *outputSession) requestClose(reason string) {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if s.closeReason == "" {
		s.closeReason = reason
		s.cancel()
	}
}

func (s *outputSession) closeWithReason(reason string) {
	s.closeOnce.Do(func() {
		s.requestClose(reason)
		s.inputMu.Lock()
		subscriber := s.subscriber
		s.inputActive = false
		closeReason := s.closeReason
		s.inputMu.Unlock()
		if subscriber.Stop != nil {
			subscriber.Stop()
		}
		if s.writer.conn != nil {
			_ = s.writer.conn.Close()
			s.allocator.Release(s.localPort)
		}
		s.writeMu.Lock()
		s.playback.end(0, closeReason)
		s.writeMu.Unlock()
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
