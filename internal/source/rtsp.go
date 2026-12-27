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
	for ctx.Err() == nil {
		s.stats.state.Store(connecting)
		attemptCtx, cancelAttempt := context.WithCancel(ctx)
		var recovered atomic.Bool
		var probeDone chan struct{}
		if s.stats.backup.Load() && s.BackupURL != "" && s.PrimaryProbeInterval > 0 {
			probeDone = make(chan struct{})
			go func() {
				defer close(probeDone)
				s.watchPrimary(attemptCtx, cancelAttempt, &recovered)
			}()
		}
		stable, err := s.runOnce(attemptCtx, &clock)
		cancelAttempt()
		if probeDone != nil {
			<-probeDone
		}
		if recovered.Load() {
			s.stats.backup.Store(false)
			attempt = 0
			if s.Logger != nil {
				s.Logger.Info("RTSP primary recovered; returning from backup", "source", s.ID)
			}
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stable {
			attempt = 0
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

func (s *RTSPSource) watchPrimary(ctx context.Context, cancel context.CancelFunc, recovered *atomic.Bool) {
	timer := time.NewTimer(s.PrimaryProbeInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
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
			timer.Reset(s.PrimaryProbeInterval)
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
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		client.Close()
		close(closed)
	})
	defer func() {
		if !stop() {
			<-closed
		}
		client.Close()
	}()
	desc, _, err := client.Describe(u)
	if err != nil || desc == nil {
		return false
	}
	var video *format.H264
	if desc.FindFormat(&video) != nil {
		return true
	}
	var hevc *format.H265
	return desc.FindFormat(&hevc) != nil
}

func (s *RTSPSource) currentURL() string {
	if s.stats.backup.Load() {
		return s.BackupURL
	}
	return s.URL
}

func (s *RTSPSource) runOnce(ctx context.Context, clock *sourceClock) (bool, error) {
	address := s.currentURL()
	u, err := base.ParseURL(address)
	if err != nil {
		return false, fmt.Errorf("parse RTSP URL: %w", err)
	}
	client := &gortsplib.Client{
		Scheme: u.Scheme, Host: u.Host, ReadTimeout: s.ReadTimeout, WriteTimeout: 10 * time.Second,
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
	client.OnTransportSwitch = func(err error) {
		if s.Logger != nil {
			s.Logger.Info("RTSP transport switched", "source", s.ID, "reason", secrets.RedactRTSPError(err, address))
		}
	}
	client.OnPacketsLost = func(lost uint64) {
		// gortsplib aggregates losses on *all* tracks. Only a gap in the
		// reordered video sequence should invalidate the current picture.
		s.stats.lostPackets.Add(lost)
	}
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
		s.Fanout.SetAudioFormat(audioCodec, audioFormat.SampleRate, audioFormat.ChannelCount)
	} else {
		s.Fanout.SetAudioFormat("", 8000, 1)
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
	requests := newKeyframeRequester(s.KeyframeRequest, response.Body, desc, video, track.format.PayloadType())

	// UDP tracks can deliver concurrently. Publish in mux order, including
	// the first random access frame after a discontinuity.
	var mediaMu sync.Mutex
	var sequence videoSequence
	var firstVideo, lastVideo, lastPacket time.Time
	var stalled atomic.Bool
	reset := false
	ready := false
	s.stats.state.Store(waitingKeyframe)
	client.OnPacketRTP(video, track.format, func(pkt *rtp.Packet) {
		s.stats.bytes.Add(uint64(len(pkt.Payload)))
		mediaMu.Lock()
		defer mediaMu.Unlock()
		if firstVideo.IsZero() {
			lastPacket = time.Now()
		}
		if sequence.gap(pkt) {
			if ready && s.Logger != nil {
				s.Logger.Warn("RTSP video discontinuity, waiting for a keyframe", "source", s.ID)
			}
			reset = true
		}
		if requests != nil && s.Fanout.Active() && requests.due(s.Fanout.KeyframeEpoch(), reset) {
			// A random access frame in this very packet satisfies the request.
			defer requests.send(s, client, video, track.format, pkt.SSRC)
		}
		pts, ok := client.PacketPTS(video, pkt)
		if !ok {
			return
		}
		if track.discardOversizedTimestamp(pts) {
			return
		}
		if reset {
			ready = false
			s.stats.state.Store(waitingKeyframe)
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
			ready, reset = false, true
			s.stats.state.Store(waitingKeyframe)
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
		if err := s.publish(programMuxer, clock, unit); err != nil {
			ready, reset = false, true
			s.stats.state.Store(waitingKeyframe)
			if s.Logger != nil {
				s.Logger.Warn("MPEG-PS video mux failed", "source", s.ID, "error", err)
			}
			return
		}
		if requests != nil && unit.Random {
			requests.pending = false
		}
		if firstVideo.IsZero() {
			firstVideo = unit.Received
		}
		s.stats.picture(unit, lastVideo)
		lastVideo = unit.Received
		s.stats.pts.Store(unit.PTS90k + clock.offset)
		s.stats.lastFrame.Store(lastVideo)
		if !ready {
			s.stats.state.Store(streaming)
			ready = true
		}
	})
	if audioMedia != nil {
		client.OnPacketRTP(audioMedia, audioFormat, func(pkt *rtp.Packet) {
			s.stats.bytes.Add(uint64(len(pkt.Payload)))
			mediaMu.Lock()
			defer mediaMu.Unlock()
			if !ready {
				return
			}
			// Maintain the extended RTP clock across long periods without viewers.
			pts, ok := client.PacketPTS(audioMedia, pkt)
			if !ok || !s.Fanout.Active() {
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
			unit := media.AccessUnit{Codec: audioCodec, Payload: payload, PTS90k: pts90k, DTS90k: pts90k, Received: time.Now()}
			if s.Fanout.UnitsActive() {
				unit.Payload = append([]byte(nil), payload...)
			}
			if err := s.publish(programMuxer, clock, unit); err != nil && s.Logger != nil {
				s.Logger.Warn("MPEG-PS audio mux failed", "source", s.ID, "error", err)
			}
		})
	}
	if _, err := client.Play(nil); err != nil {
		return false, fmt.Errorf("play RTSP source: %w", err)
	}
	s.stats.connected.Store(time.Now())
	defer s.stats.connected.Store(time.Time{})
	// Audio or RTCP can keep a dead video connection alive. Before the
	// first picture accept any video packet so a long initial GOP is safe.
	// Recheck the latest arrival under the lock when the timer fires.
	mediaMu.Lock()
	var watchdog *time.Timer
	watchdog = time.AfterFunc(client.ReadTimeout, func() {
		mediaMu.Lock()
		if watchdog == nil {
			mediaMu.Unlock()
			return
		}
		last := lastVideo
		if last.IsZero() {
			last = lastPacket
		}
		if remaining := client.ReadTimeout - time.Since(last); remaining > 0 {
			watchdog.Reset(remaining)
			mediaMu.Unlock()
			return
		}
		stalled.Store(true)
		mediaMu.Unlock()
		client.Close()
	})
	mediaMu.Unlock()
	err = client.Wait()
	mediaMu.Lock()
	watchdog.Stop()
	watchdog = nil
	mediaMu.Unlock()
	if stalled.Load() {
		err = fmt.Errorf("video stalled for %v", client.ReadTimeout)
	}
	return lastVideo.Sub(firstVideo) >= 5*time.Second, err
}

// Each RTSP connection starts a fresh clock. GB dialogs can survive a
// reconnect, so carry one offset for both tracks across connections.
type sourceClock struct {
	offset       int64
	lastPTS      int64
	lastReceived time.Time
}

func (s *RTSPSource) publish(mux *media.ProgramMuxer, clock *sourceClock, unit media.AccessUnit) error {
	offset := clock.offset
	if unit.Discontinuity {
		// Leave room for reordered pictures with a negative initial DTS.
		firstDTS := int64(0)
		if !clock.lastReceived.IsZero() {
			gap := unit.Received.Sub(clock.lastReceived)
			firstDTS = clock.lastPTS + max(1, gap.Milliseconds())*90
		}
		offset = max(offset, firstDTS-unit.DTS90k)
	}
	unit.PTS90k += offset
	unit.DTS90k += offset
	if s.History != nil {
		s.History.Add(unit)
	}
	if !s.Fanout.Active() {
		clock.offset = offset
		clock.lastPTS = max(clock.lastPTS, unit.PTS90k)
		clock.lastReceived = unit.Received
		return nil
	}
	if err := s.Fanout.PublishUnit(unit); err != nil {
		return err
	}
	if s.Fanout.PSActive() {
		if err := mux.MuxAndPublish(unit, s.Fanout); err != nil {
			return err
		}
	}
	clock.offset = offset
	clock.lastPTS = max(clock.lastPTS, unit.PTS90k)
	clock.lastReceived = unit.Received
	return nil
}
