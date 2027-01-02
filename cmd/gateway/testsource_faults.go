package main

import (
	"bytes"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/pion/rtp"
)

const (
	maxVirtualRTSPFaults        = 32
	virtualAudioStep            = 20 * time.Millisecond
	virtualAudioPacketsPerFrame = int(time.Second / virtualRTSPFrameRate / virtualAudioStep)
)

type virtualRTSPFault struct {
	frame    uint64
	kind     string
	duration time.Duration
}

type virtualRTSPPlan []virtualRTSPFault

func (p *virtualRTSPPlan) add(value string) error {
	if len(*p) >= maxVirtualRTSPFaults || len(value) > 64 {
		return errors.New("limit is 32 RTSP faults of at most 64 bytes each")
	}
	position, action, _ := strings.Cut(value, ":")
	frame, err := strconv.ParseUint(position, 10, 32)
	if err != nil || frame < 2 || frame > 18000 || len(*p) > 0 && frame <= (*p)[len(*p)-1].frame {
		return errors.New("RTSP fault frames must increase strictly within 2-18000")
	}
	kind, arg, hasArg := strings.Cut(action, ":")
	var duration time.Duration
	switch kind {
	case "audio-loss", "video-loss", "reorder":
		if hasArg {
			return errors.New("packet faults use FRAME:audio-loss, FRAME:video-loss or FRAME:reorder")
		}
	case "offline", "jump":
		duration, err = time.ParseDuration(arg)
		if err != nil || duration == 0 || duration%time.Millisecond != 0 {
			return errors.New("offline and jump need a nonzero duration in whole milliseconds")
		}
		if kind == "offline" && (duration < 100*time.Millisecond || duration > 30*time.Second) {
			return errors.New("offline duration must be 100ms to 30s")
		}
		if kind == "jump" && (duration < -10*time.Second || duration > 10*time.Second) {
			return errors.New("jump must be within -10s to 10s")
		}
	default:
		return errors.New("unknown RTSP fault, use audio-loss, video-loss, reorder, offline or jump")
	}
	*p = append(*p, virtualRTSPFault{frame: frame, kind: kind, duration: duration})
	return nil
}

func (p virtualRTSPPlan) validate(httpAddr, rtspAddr string, limit time.Duration) error {
	if len(p) == 0 {
		if limit != 0 {
			return errors.New("--rtsp-duration requires --rtsp-fault")
		}
		return nil
	}
	for _, addr := range []string{httpAddr, rtspAddr} {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("--rtsp-fault requires loopback --listen and --rtsp-listen addresses")
		}
	}
	if limit == 0 {
		return nil // default one hour also covers 32 outages of 30s each
	}
	if limit < time.Second || limit > time.Hour {
		return errors.New("--rtsp-duration must be 1s to 1h")
	}
	minimum := time.Duration(p[len(p)-1].frame) * time.Second / virtualRTSPFrameRate
	for _, fault := range p {
		if fault.kind == "offline" {
			minimum += fault.duration
		}
	}
	if limit < minimum {
		return errors.New("--rtsp-duration is shorter than the RTSP fault plan")
	}
	return nil
}

type virtualRTSPStats struct {
	Frame      uint64 `json:"frame"`
	Sessions   int    `json:"sessions"`
	Playing    int    `json:"playing"`
	Starts     uint64 `json:"starts"`
	Offline    bool   `json:"offline"`
	Applied    int    `json:"applied"`
	Total      int    `json:"total"`
	Last       string `json:"last,omitempty"`
	NextFrame  uint64 `json:"next_frame,omitempty"`
	AudioLoss  int    `json:"audio_loss"`
	VideoLoss  int    `json:"video_loss"`
	Reordered  int    `json:"reordered"`
	Jumps      int    `json:"jumps"`
	ClockMS    int64  `json:"clock_ms"`
	Outages    int    `json:"outages"`
	Recoveries int    `json:"recoveries"`
}

// Only the synthetic stream in test-source owns this state. The schedule is
// shared by all its readers and survives reconnects. mu guards the counters.
type virtualRTSPDrill struct {
	plan  virtualRTSPPlan
	audio *description.Media
	wake  chan struct{}
	stats virtualRTSPStats
}

func newVirtualRTSPDrill(plan virtualRTSPPlan) *virtualRTSPDrill {
	return &virtualRTSPDrill{
		plan: plan,
		wake: make(chan struct{}, 1),
		audio: &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{
			&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1},
		}},
		stats: virtualRTSPStats{Total: len(plan)},
	}
}

func (s *virtualRTSPSource) drillStatus() virtualRTSPStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := s.drill.stats
	stats.Sessions = len(s.sessions)
	if stats.Applied < stats.Total {
		stats.NextFrame = s.drill.plan[stats.Applied].frame
	}
	return stats
}

// gortsplib attaches the active reader after OnPlay and before the RTP-Info
// response. Don't consume the first IDR for a client still in SETUP.
func (s *virtualRTSPSource) OnResponse(conn *gortsplib.ServerConn, res *base.Response) {
	if s.drill == nil || res.StatusCode != base.StatusOK {
		return
	}
	if _, play := res.Header["RTP-Info"]; !play {
		return
	}
	ss := conn.Session()
	s.mu.Lock()
	defer s.mu.Unlock()
	if active, ok := s.sessions[ss]; !ok || active || s.drill.stats.Offline {
		return
	}
	s.sessions[ss] = true
	stats := &s.drill.stats
	stats.Playing++
	if stats.Playing == 1 {
		stats.Starts++
		if stats.Recoveries < stats.Outages {
			stats.Recoveries++
		}
		select {
		case s.drill.wake <- struct{}{}:
		default:
		}
	}
}

// Called under mu, exactly once per video tick with active clients.
func (s *virtualRTSPSource) nextFault() virtualRTSPFault {
	d := s.drill
	stats := &d.stats
	if stats.Applied >= len(d.plan) || d.plan[stats.Applied].frame != stats.Frame+1 {
		stats.Frame++
		return virtualRTSPFault{}
	}
	fault := d.plan[stats.Applied]
	stats.Applied++
	stats.Last = fault.kind
	switch fault.kind {
	case "offline":
		// Reject new sessions before cancelling the existing TCP readers.
		// ServerSession.Close requests cancellation without waiting for callbacks.
		stats.Outages++
		stats.Offline = true
		for session := range s.sessions {
			s.sessions[session] = false
			session.Close()
		}
		stats.Playing = 0
		return fault // resume at this frame number, with a fresh IDR
	case "audio-loss":
		stats.AudioLoss++
	case "video-loss":
		stats.VideoLoss++
	case "reorder":
		stats.Reordered++
	case "jump":
		stats.Jumps++
		stats.ClockMS += fault.duration.Milliseconds()
	}
	stats.Frame++
	return fault
}

func (s *virtualRTSPSource) publishDrill(encoder *rtph264.Encoder) error {
	d := s.drill
	audio := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8}, Payload: bytes.Repeat([]byte{0xd5}, 160)}
	var videoPTS uint32
	var group uint64
	var frame, phase int
	ticker := time.NewTicker(virtualAudioStep)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		if d.stats.Playing == 0 {
			s.mu.Unlock()
			ticker.Stop()
			select {
			case <-s.ctx.Done():
				return nil
			case <-d.wake:
				ticker.Reset(virtualAudioStep)
			}
			continue
		}
		if group != d.stats.Starts {
			group, frame, phase = d.stats.Starts, 0, 0
		}
		var fault virtualRTSPFault
		if phase == 0 {
			fault = s.nextFault()
		}
		s.mu.Unlock()

		if fault.kind == "offline" {
			ticker.Reset(fault.duration)
			select {
			case <-s.ctx.Done():
				return nil
			case <-ticker.C:
			}
			s.mu.Lock()
			d.stats.Offline = false
			s.mu.Unlock()
			ticker.Reset(virtualAudioStep)
			continue
		}
		if phase == 0 {
			if fault.kind == "jump" {
				videoPTS += uint32(fault.duration.Milliseconds() * 90)
				audio.Timestamp += uint32(fault.duration.Milliseconds() * 8)
			}
			if err := s.writeVideo(encoder, frame, videoPTS, fault.kind); err != nil {
				return err
			}
			frame = (frame + 1) % len(s.frames)
			videoPTS += 90000 / virtualRTSPFrameRate
		}
		if fault.kind != "audio-loss" {
			if err := s.stream.WritePacketRTP(d.audio, audio); err != nil {
				return err
			}
		}
		audio.SequenceNumber++
		audio.Timestamp += uint32(len(audio.Payload))
		phase = (phase + 1) % virtualAudioPacketsPerFrame
		select {
		case <-s.ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
