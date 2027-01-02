package source

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtplpcm"
	h264codec "github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	h265codec "github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"streambridge/internal/media"
	"streambridge/internal/secrets"
)

type RTSPSource struct {
	Generation           uint64
	ID                   string
	URL                  string
	BackupURL            string
	MinDelay             time.Duration
	MaxDelay             time.Duration
	Fanout               *media.Fanout
	Transport            string
	ListenIP             string
	Logger               *slog.Logger
	OnDemand             bool
	IdleTimeout          time.Duration
	ReadTimeout          time.Duration
	PrimaryProbeInterval time.Duration
	PSMuxRateKbps        int
	KeyframeRequest      string
	History              *media.HistoryRing
	stats                sourceStats
}

func (s *RTSPSource) Run(ctx context.Context) error {
	if s.OnDemand {
		return s.runOnDemand(ctx)
	}
	return s.pull(ctx)
}

func (s *RTSPSource) pull(ctx context.Context) error {
	backoff := newBackoff(s.MinDelay, s.MaxDelay)
	var clock sourceClock
	primary := s.URL
	defer func() { s.stats.backup.Store(false) }()
	attempt := 0
	primaryRecoveryFailures := 0
	primaryCandidate := false
	for ctx.Err() == nil {
		s.stats.state.Store(connecting)
		attemptCtx, cancelAttempt := context.WithCancel(ctx)
		var recovered atomic.Bool
		var backupReady chan struct{}
		var probeDone chan struct{}
		if s.stats.backup.Load() && s.BackupURL != "" && s.PrimaryProbeInterval > 0 {
			backupReady = make(chan struct{})
			probeDone = make(chan struct{})
			probeInterval := primaryProbeDelay(s.PrimaryProbeInterval, primaryRecoveryFailures)
			go func() {
				defer close(probeDone)
				s.watchPrimary(attemptCtx, cancelAttempt, backupReady, &recovered, probeInterval)
			}()
		}
		stable, err := s.runOnce(attemptCtx, &clock, primaryCandidate, backupReady)
		cancelAttempt()
		if probeDone != nil {
			<-probeDone
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if recovered.Load() {
			s.stats.backup.Store(false)
			primaryCandidate = true
			attempt = 0
			if s.Logger != nil {
				s.Logger.Info("RTSP primary description available; trying primary media", "source", s.ID)
			}
			continue
		}
		if stable {
			attempt = 0
			if !s.stats.backup.Load() {
				primaryRecoveryFailures = 0
			}
		}
		if primaryCandidate {
			primaryCandidate = false
			if !stable {
				primaryRecoveryFailures++
				if s.Logger != nil {
					nextProbe := primaryProbeDelay(s.PrimaryProbeInterval, primaryRecoveryFailures)
					s.Logger.Warn("RTSP primary recovery probe passed but its media session did not remain healthy; continuing on backup",
						"source", s.ID, "primary_recovery_failures", primaryRecoveryFailures, "next_probe_seconds", int64(nextProbe/time.Second))
				}
			}
		}
		s.stats.state.Store(retrying)
		s.stats.retries.Add(1)
		attempt++
		if s.Logger != nil {
			s.Logger.Warn("RTSP source stopped; retrying", "source", s.ID, "attempt", attempt, "error", secrets.RedactRTSPError(err, s.currentURL()))
		}
		if s.BackupURL != "" && s.BackupURL != primary {
			s.stats.backup.Store(!s.stats.backup.Load())
			if attempt == 1 {
				continue
			}
		}
		if err := backoff.Wait(ctx, attempt-1); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *RTSPSource) watchPrimary(ctx context.Context, cancel context.CancelFunc, backupReady <-chan struct{}, recovered *atomic.Bool, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-backupReady:
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if ctx.Err() != nil {
				return
			}
			available := s.primaryAvailable(ctx)
			if ctx.Err() != nil {
				return
			}
			s.stats.recordPrimaryProbe(time.Now(), available)
			if available {
				recovered.Store(true)
				cancel()
				return
			}
			timer.Reset(interval)
		}
	}
}

// primaryAvailable sends a bounded DESCRIBE request only. It does not SETUP or
// PLAY a second video stream while the backup is carrying media.
func (s *RTSPSource) primaryAvailable(ctx context.Context) bool {
	u, err := base.ParseURL(s.URL)
	if err != nil {
		return false
	}
	const probeTimeout = 3 * time.Second
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	client := &gortsplib.Client{
		Scheme: u.Scheme, Host: u.Host, ReadTimeout: probeTimeout, WriteTimeout: probeTimeout,
		DialContext: (&net.Dialer{Timeout: probeTimeout}).DialContext,
	}
	if s.ListenIP != "" {
		ip := net.ParseIP(s.ListenIP)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
			return false
		}
		client.DialContext = (&net.Dialer{Timeout: probeTimeout, LocalAddr: &net.TCPAddr{IP: ip}}).DialContext
	}
	switch s.Transport {
	case "tcp":
		protocol := gortsplib.ProtocolTCP
		client.Protocol = &protocol
	case "udp":
		protocol := gortsplib.ProtocolUDP
		client.Protocol = &protocol
	}
	if err := client.Start(); err != nil {
		return false
	}
	stop := context.AfterFunc(ctx, client.Close)
	defer func() {
		stop()
		client.Close()
	}()
	desc, _, err := client.Describe(u)
	if err != nil || desc == nil || ctx.Err() != nil {
		return false
	}
	var video *format.H264
	if desc.FindFormat(&video) != nil {
		_, err = video.CreateDecoder()
		return err == nil
	}
	var hevc *format.H265
	if desc.FindFormat(&hevc) != nil {
		_, err = hevc.CreateDecoder()
		return err == nil
	}
	return false
}

const maxPrimaryRecoveryProbeInterval = 5 * time.Minute

// primaryProbeDelay backs off after a successful DESCRIBE is followed by an
// unusable PLAY or a video watchdog timeout. The backup remains the only
// active media session while the failed primary recovers.
func primaryProbeDelay(base time.Duration, failures int) time.Duration {
	if base <= 0 {
		base = 30 * time.Second
	}
	delay := base
	for range failures {
		if delay >= maxPrimaryRecoveryProbeInterval {
			return delay
		}
		delay *= 2
		if delay > maxPrimaryRecoveryProbeInterval {
			delay = maxPrimaryRecoveryProbeInterval
		}
	}
	return delay
}

func (s *RTSPSource) currentURL() string {
	if s.stats.backup.Load() {
		return s.BackupURL
	}
	return s.URL
}

const maxFailoverStartup = 30 * time.Second

func (s *RTSPSource) runOnce(ctx context.Context, clock *sourceClock, primaryCandidate bool, backupReady chan<- struct{}) (stable bool, runErr error) {
	address := s.currentURL()
	u, err := base.ParseURL(address)
	if err != nil {
		return false, fmt.Errorf("parse RTSP URL: %w", err)
	}
	videoTimeout := s.ReadTimeout
	if videoTimeout == 0 {
		videoTimeout = 10 * time.Second
	}
	// gortsplib stores both TCP and UDP packet times as whole Unix seconds.
	// Its transport check can therefore see almost one extra second of
	// inactivity. Keep the precise video watchdog and trial budget below.
	client := &gortsplib.Client{
		Scheme: u.Scheme, Host: u.Host, ReadTimeout: videoTimeout + time.Second, WriteTimeout: 10 * time.Second,
	}
	if s.ListenIP != "" {
		ip := net.ParseIP(s.ListenIP)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
			return false, fmt.Errorf("invalid RTSP local unicast IP")
		}
		client.DialContext = (&net.Dialer{LocalAddr: &net.TCPAddr{IP: ip}}).DialContext
		// gortsplib chooses an even/odd pair for each track. Bind both to
		// the control connection's local IP, including during auto setup.
		client.ListenPacket = func(network, address string) (net.PacketConn, error) {
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			return net.ListenPacket(network, net.JoinHostPort(ip.String(), port))
		}
	}
	switch s.Transport {
	case "tcp":
		protocol := gortsplib.ProtocolTCP
		client.Protocol = &protocol
	case "udp":
		protocol := gortsplib.ProtocolUDP
		client.Protocol = &protocol
	}
	var interleaved atomic.Bool
	client.OnTransportSwitch = func(err error) {
		// Auto mode can fall back from UDP to TCP after PLAY.
		interleaved.Store(true)
		if s.Logger != nil {
			s.Logger.Info("RTSP transport switched", "source", s.ID, "reason", secrets.RedactRTSPError(err, address))
		}
	}
	// The aggregate callback has no track or SSRC and may charge the new
	// sender's random sequence origin as a loss. Count per track below.
	client.OnPacketsLost = func(uint64) {}
	client.OnDecodeError = func(err error) {
		if s.Logger != nil {
			s.Logger.Debug("RTSP packet decode warning", "source", s.ID, "error", secrets.RedactRTSPError(err, address))
		}
	}
	if err := client.Start(); err != nil {
		return false, fmt.Errorf("start RTSP client: %w", err)
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, client.Close)
	defer stop()

	// UDP tracks can deliver concurrently. Publish in mux order, including
	// the first random access frame after a discontinuity.
	var mediaMu sync.Mutex
	var firstVideo, lastVideo, lastPacket time.Time
	var trialTimer *time.Timer
	var trialExpired atomic.Bool
	if primaryCandidate {
		// Include control requests and time for automatic UDP to TCP fallback.
		// A rejected or unusable trial must relinquish the backup within a
		// fixed budget, including when the configured read timeout is large.
		budget := 3 * videoTimeout
		if client.Protocol == nil {
			budget += client.InitialUDPReadTimeout
		}
		budget = min(budget, maxFailoverStartup)
		trialTimer = time.AfterFunc(budget, func() {
			mediaMu.Lock()
			expired := firstVideo.IsZero()
			trialExpired.Store(expired)
			mediaMu.Unlock()
			if expired {
				client.Close()
			}
		})
		defer func() {
			trialTimer.Stop()
			if trialExpired.Load() && ctx.Err() == nil {
				runErr = fmt.Errorf("RTSP primary did not deliver a random access frame within %v: %w", budget, runErr)
			}
		}()
	}

	desc, response, err := client.Describe(u)
	if err != nil {
		return false, fmt.Errorf("describe RTSP source: %w", err)
	}
	var h264Format *format.H264
	var h265Format *format.H265
	var video *description.Media
	var track videoTrack
	if m := desc.FindFormat(&h264Format); m != nil {
		video = m
		track = videoTrack{codec: media.CodecH264, format: h264Format, randomAccess: h264codec.IsRandomAccess,
			params: [][]byte{h264Format.SPS, h264Format.PPS}}
	} else if m := desc.FindFormat(&h265Format); m != nil {
		video = m
		track = videoTrack{codec: media.CodecH265, format: h265Format, randomAccess: h265codec.IsRandomAccess,
			params: [][]byte{h265Format.VPS, h265Format.SPS, h265Format.PPS}}
	} else {
		return false, fmt.Errorf("RTSP source has no H264 or H265 video track")
	}
	if err := track.reset(); err != nil {
		return false, fmt.Errorf("create %s RTP decoder: %w", track.codec, err)
	}
	var audioMedia *description.Media
	var audioFormat *format.G711
	var audioDecoder *rtplpcm.Decoder
	var audioCodec media.Codec
	if m := desc.FindFormat(&audioFormat); m != nil {
		audioMedia = m
		var createErr error
		audioDecoder, createErr = audioFormat.CreateDecoder()
		if createErr != nil {
			return false, fmt.Errorf("create G711 RTP decoder: %w", createErr)
		}
		if audioFormat.MULaw {
			audioCodec = media.CodecG711U
		} else {
			audioCodec = media.CodecG711A
		}
	}
	programMuxer, err := media.NewProgramMuxerWithRate(track.codec, audioCodec, s.PSMuxRateKbps)
	if err != nil {
		return false, fmt.Errorf("create MPEG-PS muxer: %w", err)
	}
	tracks := []*description.Media{video}
	if audioMedia != nil && audioMedia != video {
		tracks = append(tracks, audioMedia)
	}
	if err := client.SetupAll(desc.BaseURL, tracks); err != nil {
		return false, fmt.Errorf("setup RTSP tracks: %w", err)
	}
	transport := client.Transport().Session.Protocol
	interleaved.Store(transport == gortsplib.ProtocolTCP)
	autoUDP := client.Protocol == nil && transport == gortsplib.ProtocolUDP
	requests := newKeyframeRequester(s.KeyframeRequest, response.Body, desc, video, track.format.PayloadType())

	clock.newConnection = true
	var videoSequence, audioSequence rtpSequence
	var videoLoss, audioLoss interleavedLoss
	var videoClock, audioClock rtspTrackClock
	var stallErr error // guarded by mediaMu
	reset := false
	ready := false
	s.stats.state.Store(waitingKeyframe)
	var boundary videoBoundary
	var pendingAudio tcpAudioProbe
	resetVideo := func() {
		track.decoder = nil
		ready, reset = false, true
		s.stats.state.Store(waitingKeyframe)
	}
	consumeVideo := func(pkt *rtp.Packet, pts int64) {
		if track.discardOversizedTimestamp(pts) {
			return
		}
		if reset {
			if err := track.reset(); err != nil {
				if s.Logger != nil {
					s.Logger.Warn("RTSP decoder reset failed", "source", s.ID, "error", err)
				}
				return
			}
			reset = false
		}
		unit, err := track.decode(pkt, pts, !ready)
		if err != nil {
			resetVideo()
			oversized := errors.Is(err, errAccessUnitTooLarge)
			if oversized {
				s.stats.oversizedAccessUnits.Add(1)
			}
			if s.Logger != nil {
				if oversized {
					s.Logger.Warn("RTSP video access unit exceeds 8 MiB; waiting for a keyframe", "source", s.ID)
				} else {
					s.Logger.Warn("RTSP video decode failed, waiting for a keyframe", "source", s.ID, "error", secrets.RedactRTSPError(err, address))
				}
			}
			return
		}
		if len(unit.NALUs) == 0 {
			return
		}
		if pendingAudio.packet != nil && (unit.Discontinuity || unit.Received.Sub(pendingAudio.at) > videoTimeout) {
			pendingAudio.packet = nil
		}
		if firstVideo.IsZero() {
			// Downstream track selection must see the codec of the source
			// that actually supplied a random access unit. SETUP/PLAY
			// may fail even after DESCRIBE announced a different audio track.
			if audioFormat != nil {
				s.Fanout.SetAudioFormat(audioCodec, audioFormat.SampleRate, audioFormat.ChannelCount)
			} else {
				s.Fanout.SetAudioFormat("", 8000, 1)
			}
		}
		if unit.Discontinuity {
			s.stats.videoBoundary.Store(unit.Received)
		}
		if err := s.publish(programMuxer, clock, unit); err != nil {
			resetVideo()
			if s.Logger != nil {
				s.Logger.Warn("MPEG-PS video mux failed", "source", s.ID, "error", err)
			}
			return
		}
		if requests != nil && unit.Random {
			requests.recovered()
		}
		if firstVideo.IsZero() {
			firstVideo = unit.Received
			if trialTimer != nil {
				trialTimer.Stop()
			}
			if backupReady != nil {
				close(backupReady)
			}
		}
		s.stats.picture(unit, clock.lastVideo)
		lastVideo = unit.Received
		clock.lastVideo = lastVideo
		s.stats.pts.Store(unit.PTS90k + clock.offset + clock.videoOffset)
		s.stats.lastFrame.Store(lastVideo)
		if !ready {
			s.stats.state.Store(streaming)
			ready = true
		}
	}
	client.OnPacketRTP(video, track.format, func(pkt *rtp.Packet) {
		s.stats.bytes.Add(uint64(len(pkt.Payload)))
		mediaMu.Lock()
		defer mediaMu.Unlock()
		gap, lost := videoSequence.observe(pkt)
		if interleaved.Load() {
			videoLoss.observe(&s.stats.lostPackets, pkt)
		} else if lost != 0 {
			s.stats.lostPackets.Add(uint64(lost))
		}
		now := time.Now()
		if firstVideo.IsZero() {
			if trialExpired.Load() || stallErr != nil {
				return
			}
			lastPacket = now
		}
		start, end := nalBounds(track.codec, pkt.Payload)
		if gap || boundary.interrupted(pkt, start) {
			if ready && s.Logger != nil {
				s.Logger.Warn("RTSP video discontinuity, waiting for a keyframe", "source", s.ID)
			}
			boundary = videoBoundary{}
			resetVideo()
		}
		if requests != nil && s.Fanout.Active() && requests.due(s.Fanout.KeyframeEpoch(), reset) {
			// A random access frame in this very packet satisfies the request.
			defer requests.send(s, client, video, track.format, pkt.SSRC)
		}
		pts, ok := videoClock.pts(client, video, pkt, track.format.ClockRate(), now)
		if ok {
			boundary.push(pkt, pts, end, consumeVideo)
		}
	})
	if audioMedia != nil {
		consumeAudio := func(pkt *rtp.Packet, now time.Time) {
			// Maintain the extended RTP clock across long periods without viewers.
			pts, ok := audioClock.pts(client, audioMedia, pkt, audioFormat.ClockRate(), now)
			if ok {
				audioClock.audioSamples = uint32(len(pkt.Payload) / audioFormat.ChannelCount)
			}
			if !ok || !ready || !s.Fanout.Active() && s.History == nil {
				return
			}
			payload, err := audioDecoder.Decode(pkt)
			if err != nil {
				if s.Logger != nil {
					s.Logger.Warn("G711 decode failed", "source", s.ID, "error", err)
				}
				return
			}
			pts90k := media.ScaleClockTo90k(pts, int64(audioFormat.ClockRate()))
			unit := media.AccessUnit{Codec: audioCodec, Payload: payload, PTS90k: pts90k, DTS90k: pts90k, Received: now}
			// gortsplib gives each accepted RTP packet its own backing array.
			// Share an exact interleaved payload just like a video NALU, but
			// compact oversized UDP buffers, padding and variable-length headers
			// before retaining them in the encoded-unit queues.
			if (cap(payload) > len(payload) || pkt.Extension) && s.Fanout.UnitsActive() {
				unit.Payload = append([]byte(nil), payload...)
			}
			if err := s.publish(programMuxer, clock, unit); err != nil && s.Logger != nil {
				s.Logger.Warn("MPEG-PS audio mux failed", "source", s.ID, "error", err)
			}
		}
		client.OnPacketRTP(audioMedia, audioFormat, func(pkt *rtp.Packet) {
			s.stats.bytes.Add(uint64(len(pkt.Payload)))
			mediaMu.Lock()
			defer mediaMu.Unlock()
			tcp := interleaved.Load()
			if tcp {
				// Every G.711 packet is a complete audio unit. Only advance
				// the clock on the accepted sequence, never on a duplicate.
				if !audioLoss.observe(&s.stats.lostPackets, pkt) {
					return
				}
				audioLoss.finish(&s.stats.lostPackets)
			} else if _, lost := audioSequence.observe(pkt); lost != 0 {
				s.stats.lostPackets.Add(uint64(lost))
			}
			if firstVideo.IsZero() {
				return
			}
			now := time.Now()
			if tcp && audioClock.audioRewound(pkt) {
				if !pendingAudio.confirms(pkt, now, audioFormat, videoTimeout) {
					pendingAudio = tcpAudioProbe{packet: pkt, at: now}
					return
				}
				consumeAudio(pendingAudio.packet, pendingAudio.at)
			}
			pendingAudio.packet = nil
			consumeAudio(pkt, now)
		})
	}
	if s.BackupURL != "" && s.BackupURL != s.URL {
		// Let failed renditions queue for a fresh IDR before PLAY. A control
		// probe alone says nothing about which camera will supply pictures.
		s.Fanout.AnnounceInputPath(address == s.BackupURL)
	}
	if _, err := client.Play(nil); err != nil {
		return false, fmt.Errorf("play RTSP source: %w", err)
	}
	connected := time.Now()
	s.stats.connected.Store(connected)
	defer s.stats.connected.Store(time.Time{})
	// Before the first picture allow a long GOP, but do not let predictive
	// packets alone keep a broken camera selected over a working alternative.
	// After startup only complete video pictures can extend the deadline.
	mediaMu.Lock()
	startup := connected
	if autoUDP {
		// The transport watchdog must allow gortsplib to detect missing UDP
		// and negotiate interleaved TCP before the video watchdog closes it.
		startup = startup.Add(client.InitialUDPReadTimeout)
	}
	startupDeadline := startup.Add(videoTimeout)
	var firstPictureDeadline time.Time
	if !primaryCandidate && s.BackupURL != "" && s.BackupURL != s.URL {
		// A scheduled return to primary already has a stricter trial timer.
		// Respect longer user timeouts even when they exceed the default cap.
		budget := max(videoTimeout, min(5*videoTimeout, maxFailoverStartup))
		firstPictureDeadline = startup.Add(budget)
	}
	var watchdog *time.Timer
	watchdog = time.AfterFunc(videoTimeout, func() {
		mediaMu.Lock()
		if watchdog == nil {
			mediaMu.Unlock()
			return
		}
		deadline := startupDeadline
		if !lastVideo.IsZero() {
			deadline = lastVideo.Add(videoTimeout)
		} else if !lastPacket.IsZero() {
			deadline = lastPacket.Add(videoTimeout)
			if !firstPictureDeadline.IsZero() && deadline.After(firstPictureDeadline) {
				deadline = firstPictureDeadline
			}
		}
		if remaining := time.Until(deadline); remaining > 0 {
			watchdog.Reset(remaining)
			mediaMu.Unlock()
			return
		}
		if lastVideo.IsZero() && !lastPacket.IsZero() && deadline.Equal(firstPictureDeadline) {
			stallErr = fmt.Errorf("no complete random access picture within %v of RTSP PLAY", deadline.Sub(connected))
		} else {
			stallErr = fmt.Errorf("video stalled for %v", videoTimeout)
		}
		mediaMu.Unlock()
		client.Close()
	})
	mediaMu.Unlock()
	err = client.Wait()
	mediaMu.Lock()
	videoLoss.finish(&s.stats.lostPackets)
	watchdog.Stop()
	watchdog = nil
	if stallErr != nil {
		err = stallErr
	}
	mediaMu.Unlock()
	return lastVideo.Sub(firstVideo) >= 5*time.Second, err
}

// Each RTSP connection starts a fresh clock. Carry one offset for both tracks
// across reconnects. An in-session video decoder reset can instead require a
// video-only correction: advancing audio would create a gap on a healthy track.
type sourceClock struct {
	newConnection bool
	offset        int64
	videoOffset   int64
	videoMaxPTS   int64
	videoDTS      int64
	lastPTS       int64
	lastReceived  time.Time
	lastVideo     time.Time
}

func (s *RTSPSource) publish(mux *media.ProgramMuxer, clock *sourceClock, unit media.AccessUnit) error {
	offset, videoOffset := clock.offset, clock.videoOffset
	if unit.Discontinuity {
		if clock.newConnection {
			// Leave room for reordered pictures with a negative initial DTS.
			firstDTS := int64(0)
			if !clock.lastReceived.IsZero() {
				gap := unit.Received.Sub(clock.lastReceived)
				firstDTS = clock.lastPTS + max(1, gap.Milliseconds())*90
			}
			offset = max(offset, firstDTS-unit.DTS90k)
			videoOffset = 0
		} else {
			videoOffset = max(videoOffset, clock.videoDTS+90-unit.DTS90k-offset, clock.videoMaxPTS+90-unit.PTS90k-offset)
		}
	}
	unitOffset := offset
	if unit.IsVideo() {
		unitOffset += videoOffset
	}
	unit.PTS90k += unitOffset
	unit.DTS90k += unitOffset
	if s.History != nil {
		s.History.Add(unit)
	}
	if s.Fanout.Active() {
		if err := s.Fanout.PublishUnit(unit); err != nil {
			return err
		}
		if s.Fanout.PSActive() {
			if err := mux.MuxAndPublish(unit, s.Fanout); err != nil {
				return err
			}
		}
	}
	if unit.IsVideo() {
		clock.newConnection = false
		clock.videoMaxPTS = max(clock.videoMaxPTS, unit.PTS90k)
		clock.videoDTS = unit.DTS90k
	}
	clock.offset, clock.videoOffset = offset, videoOffset
	clock.lastPTS = max(clock.lastPTS, unit.PTS90k)
	clock.lastReceived = unit.Received
	return nil
}
