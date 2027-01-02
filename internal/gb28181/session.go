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

	"streambridge/internal/config"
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
	reservation        *media.PSReservation
	releaseViewer      func()
	inputMu            sync.Mutex
	inputChanged       bool
	inputEpoch         atomic.Uint64
	closeReason        string
	allocator          *PortAllocator
	localPort          int
	tcpRemote          *net.TCPAddr
	writer             *RTPWriter
	writeMu            sync.Mutex
	waitingForKeyframe bool
	alignInputClock    bool
	clockStarted       bool
	hasProgramClock    bool
	lastMediaTime      int64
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
	if fanout.HasViewerFactory() {
		viewer, release, err := fanout.NewViewer(session.ctx)
		if err != nil {
			session.close()
			return nil, nil, err
		}
		fanout, session.releaseViewer = viewer, release
	}
	if !session.bindInput(fanout, !offer.TCP && session.releaseViewer == nil, status.PlaybackRoute{}, false) {
		session.close()
		return nil, nil, fmt.Errorf("source media session limit reached")
	}
	answer := offer.answer(deviceID, advertisedIP, session.localPort)
	return session, answer, nil
}

// replaceInput moves a dialog to a new branch without changing its SIP or
// RTP identity. Keep an unanswered INVITE pending on the new branch.
func (s *outputSession) replaceInput(next *media.Fanout, route status.PlaybackRoute) bool {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if s.ctx.Err() != nil {
		return true // the closing dialog no longer needs an input
	}
	if s.bindInput(next, s.subscriber.C != nil, route, true) {
		return true
	}
	s.requestCloseLocked("reload_media_capacity")
	return false
}

// bindInput runs under inputMu or before publishing the new session. Reserve
// the new slot first. Start a new encoder only after releasing the old slot.
func (s *outputSession) bindInput(fanout *media.Fanout, active bool, route status.PlaybackRoute, replace bool) bool {
	var next media.Subscriber
	var pending *media.PSReservation
	var ok bool
	if active {
		next, ok = fanout.Reserve(s.ctx)
	} else {
		pending, ok = fanout.ReservePS(s.ctx)
	}
	if !ok && (!replace || !active) {
		return false
	}
	if replace {
		// Invalidate output from the retired queue without waiting on the
		// writer, which may be blocked on the peer's TCP receive window.
		s.inputEpoch.Add(1)
		s.inputChanged = true
		retired := s.subscriber
		s.releaseInput()
		if !ok {
			// If this was the last viewer of a rendition, its AU queue may
			// still occupy the final source slot while the encoder drains.
			next, ok = fanout.ResumeDirectPS(s.ctx, retired)
		}
	}
	if !ok {
		return false
	}
	if active {
		next.Start()
	}
	s.subscriber, s.reservation = next, pending
	if replace {
		s.playback.replaceQueue(next.QueueMonitor(), route)
	}
	return true
}

func (s *outputSession) releaseInput() {
	if s.reservation != nil {
		s.reservation.Release()
		s.reservation = nil
	}
	if s.subscriber.Stop != nil {
		s.subscriber.Stop()
		s.subscriber = media.Subscriber{}
	}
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

func (s *outputSession) startInput() bool {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if s.reservation == nil {
		return s.subscriber.C != nil && s.ctx.Err() == nil
	}
	sub, ok := s.reservation.Activate()
	s.reservation = nil
	if ok {
		s.subscriber = sub
		s.playback.attachQueue(sub.QueueMonitor())
	}
	return ok
}

func (s *outputSession) runUDP(acked <-chan struct{}) {
	if s.releaseViewer != nil {
		select {
		case <-s.ctx.Done():
			s.close()
			return
		case <-acked:
			if !s.startInput() {
				s.close()
				return
			}
		}
	}
	s.run()
}

func (s *outputSession) runTCP(acked <-chan struct{}, listenIP string) {
	defer s.close()
	select {
	case <-s.ctx.Done():
		return
	case <-acked:
	}
	if s.releaseViewer == nil && !s.startInput() {
		return
	}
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
	if s.releaseViewer != nil && !s.startInput() {
		conn.Close()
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
		// This is a send-only media stream. A small scratch buffer drains
		// incidental input without retaining io.Discard's 8 KiB per idle peer.
		var scratch [512]byte
		var err error
		for err == nil {
			_, err = conn.Read(scratch[:])
		}
		if s.ctx.Err() == nil {
			if !errors.Is(err, io.EOF) {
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
	return s.writeFrameLocked(unit, nil)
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
		s.clockOffset = 0
	}
	epoch := s.inputEpoch.Load()
	s.inputMu.Unlock()
	// A rendition may flush after the iterator handed out this frame,
	// without changing the subscription. Claim only current media for
	// writing so a slow peer cannot leak a queued frame of the old rendition.
	publication := sub.PublicationGuard(s.ctx, unit)
	current := func() bool { return s.inputEpoch.Load() == epoch && publication.Current() }
	if !current() {
		s.waitingForKeyframe = true
		if s.playback != nil {
			s.playback.beforeWrite(unit, true, epoch)
		}
		return nil
	}
	if unit.Discontinuity && (unit.RecoveryRequired || s.target.cfg.StreamMode != "main") {
		s.waitingForKeyframe = true
	}
	skipped := s.waitingForKeyframe && !unit.Random
	if s.playback != nil {
		s.playback.beforeWrite(unit, skipped, epoch)
	}
	if skipped {
		return nil
	}
	s.waitingForKeyframe = false
	err := s.writeFrameLocked(unit, current)
	if err == nil && unit.Marker && current() {
		publication.VideoDelivered(media.DeliveryTarget{Protocol: "gb28181", ID: s.target.cfg.ID})
	}
	if err == media.ErrPublicationSuperseded {
		s.waitingForKeyframe = true
		s.alignInputClock = true
		return nil
	}
	return err
}

// inputClock only runs on the first write and when switching inputs. Do not
// commit this mapping until at least one packet has entered the transport.
func (s *outputSession) inputClock(unit *media.PSFrame) (offset, latest int64, known bool) {
	dts, known := unit.ProgramDecodeTime()
	offset = s.clockOffset
	if !s.clockStarted {
		return offset, dts + offset, known
	}
	step := int64(int32(dts + offset - s.lastMediaTime))
	if known && s.hasProgramClock {
		// An unrelated origin can look like hours of forward RTP progress.
		// Allow the actual pause plus one normal queue's worth of jitter.
		last := s.lastVideo.Load()
		if !last.IsZero() && step > (time.Since(last).Milliseconds()+config.DefaultQueueMaxMS)*90 {
			step = 90
		}
		// Keep one millisecond for PES rounding. Matching only the low
		// 32 bits can leave SCR and PES half a 33-bit cycle away.
		offset = s.lastMediaTime + max(step, 90) - dts
	} else if step < 90 {
		offset += 90 - step
	}
	return offset, dts + offset, known
}

func (s *outputSession) writeFrameLocked(unit media.PSFrame, current func() bool) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	offset, latest, hasProgramClock := s.clockOffset, s.lastMediaTime, s.hasProgramClock
	if !s.clockStarted || s.alignInputClock {
		offset, latest, hasProgramClock = s.inputClock(&unit)
	}
	firstSequence := s.writer.sequence
	err := s.writer.writeWithOffset(unit.Timestamp90k, unit.Payload, unit.Marker, offset, current)
	if err != nil && err != media.ErrPublicationSuperseded {
		var networkError net.Error
		if s.playback != nil && s.writer.tcp != nil && s.ctx.Err() == nil &&
			(errors.As(err, &networkError) || errors.Is(err, io.ErrShortWrite)) {
			s.playback.writeFailure(s.writer, unit)
		}
		return err
	}
	// A queued PS frame is smaller than the span of a uint16 RTP sequence.
	// If some of it reached the transport, account for its clock but not
	// the frame. A receiver can already have seen the timestamp.
	if err == nil || s.writer.sequence != firstSequence {
		s.clockOffset = offset
		unit.Timestamp90k += uint32(offset)
		unit.DecodeTime90k += uint32(offset)
		ptsStep := int32(unit.Timestamp90k - uint32(latest))
		dtsStep := int32(unit.DecodeTime90k - uint32(latest))
		s.lastMediaTime = latest + int64(max(0, ptsStep, dtsStep))
		s.hasProgramClock = hasProgramClock
		s.clockStarted = true
	}
	if err != nil {
		if s.playback != nil {
			s.playback.discardWrite()
		}
		return err
	}
	s.alignInputClock = false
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
	s.requestCloseLocked(reason)
}

func (s *outputSession) requestCloseLocked(reason string) {
	if s.closeReason == "" {
		s.closeReason = reason
		s.cancel()
	}
}

func (s *outputSession) closeWithReason(reason string) {
	s.closeOnce.Do(func() {
		s.requestClose(reason)
		s.inputMu.Lock()
		s.releaseInput()
		closeReason := s.closeReason
		s.inputMu.Unlock()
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
		if s.releaseViewer != nil {
			s.releaseViewer()
		}
	})
}

func (s *outputSession) log(message string, args ...any) {
	if s.logger != nil {
		s.logger.Warn(message, append([]any{"target", s.target.cfg.ID, "call_id", s.callID}, args...)...)
	}
}
