package source

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

const (
	idle uint32 = iota
	connecting
	waitingKeyframe
	streaming
	retrying
)

type sourceStats struct {
	connected            status.Instant
	videoFrames          atomic.Uint64
	bytes                atomic.Uint64
	pts                  atomic.Int64
	keyframeRequests     atomic.Uint64
	keyframeFullRounds   atomic.Uint64
	keyframeWriteErrors  atomic.Uint64
	keyframeRetries      atomic.Uint64
	state                atomic.Uint32
	videoBoundary        status.Instant
	backup               atomic.Bool
	video                atomic.Pointer[status.Video]
	lastRandom           uint64
	maxGap               atomic.Int64
	lastFrame            status.Instant
	retries              atomic.Uint64
	lostPackets          atomic.Uint64
	primaryProbes        atomic.Uint64
	primaryFailures      atomic.Uint64
	oversizedAccessUnits atomic.Uint64
	probeLastAttempt     atomic.Int64
	probeLastSuccess     atomic.Int64
}

func (s *sourceStats) recordPrimaryProbe(at time.Time, available bool) {
	s.primaryProbes.Add(1)
	s.probeLastAttempt.Store(at.UnixMilli())
	if available {
		s.probeLastSuccess.Store(at.UnixMilli())
	} else {
		s.primaryFailures.Add(1)
	}
}

// Called only by the serialized video callback. Decode SPS metadata at
// random access points, never decode pixels on the forwarding path.
func (s *sourceStats) picture(unit media.AccessUnit, last time.Time) {
	frames := s.videoFrames.Add(1)
	if !last.IsZero() {
		if gap := unit.Received.Sub(last).Milliseconds(); gap > s.maxGap.Load() {
			s.maxGap.Store(gap)
		}
	}
	if !unit.Random {
		return
	}
	v := status.Video{Codec: string(unit.Codec)}
	if s.lastRandom > 0 && !unit.Discontinuity {
		v.GOP = frames - s.lastRandom
	}
	s.lastRandom = frames
	if unit.Codec == media.CodecH264 && len(unit.NALUs) > 0 {
		var sps h264.SPS
		if sps.Unmarshal(unit.NALUs[0]) == nil {
			v.CodecParameter = media.VideoCodecParameter(unit.Codec, unit.NALUs[0])
			v.Width, v.Height, v.Depth, v.Profile, v.Level = sps.Width(), sps.Height(), sps.BitDepthLumaMinus8+8, sps.ProfileIdc, sps.LevelIdc
		}
	} else if unit.Codec == media.CodecH265 && len(unit.NALUs) > 1 {
		var sps h265.SPS
		if sps.Unmarshal(unit.NALUs[1]) == nil {
			v.CodecParameter = media.VideoCodecParameter(unit.Codec, unit.NALUs[1])
			v.Width, v.Height, v.Depth, v.Profile, v.Level = sps.Width(), sps.Height(), sps.BitDepthLumaMinus8+8, sps.ProfileTierLevel.GeneralProfileIdc, sps.ProfileTierLevel.GeneralLevelIdc
		}
	}
	s.video.Store(&v)
}

func (s *RTSPSource) Snapshot() status.Source {
	states := [...]string{"idle", "connecting", "waiting_keyframe", "streaming", "retrying"}
	now := time.Now()
	age := int64(-1)
	if last := s.stats.lastFrame.Load(); !last.IsZero() {
		age = max(0, int64(now.Sub(last)/time.Second))
	}
	flow := status.Flow{Generation: s.Generation, VideoFrames: s.stats.videoFrames.Load(), Bytes: s.stats.bytes.Load(), PTS90k: s.stats.pts.Load()}
	start := s.stats.connected.Load()
	if !start.IsZero() {
		flow.ConnectedSeconds = max(0, int64(now.Sub(start)/time.Second))
	}
	var video status.Video
	if current := s.stats.video.Load(); current != nil {
		video = *current
	}
	snapshot := status.Source{
		ID: s.ID, Flow: flow, Video: video, UsingBackup: s.stats.backup.Load(), Connection: start,
		State: states[s.stats.state.Load()], LastFrameSeconds: age, MaxInputGapMS: s.stats.maxGap.Load(),
		KeyframeRequests:    s.stats.keyframeRequests.Load(),
		KeyframeFullRounds:  s.stats.keyframeFullRounds.Load(),
		KeyframeWriteErrors: s.stats.keyframeWriteErrors.Load(),
		KeyframeRetries:     s.stats.keyframeRetries.Load(),
		LostPackets:         s.stats.lostPackets.Load(), Retries: s.stats.retries.Load(), PrimaryProbeAttempts: s.stats.primaryProbes.Load(),
		PrimaryProbeFailures: s.stats.primaryFailures.Load(), PrimaryProbeLastAttemptUnixMS: s.stats.probeLastAttempt.Load(),
		PrimaryProbeLastSuccessUnixMS: s.stats.probeLastSuccess.Load(), Overflows: s.Fanout.Overflows(),
		PSQueue: s.Fanout.PSQueueStats(), AUQueue: s.Fanout.AUQueueStats(),
		OversizedFrames: s.Fanout.OversizedFrames(), OversizedAccessUnits: s.stats.oversizedAccessUnits.Load() + s.Fanout.RejectedOversizedUnits()}
	if s.History != nil {
		history := s.History.Stats()
		snapshot.HistoryFrames, snapshot.HistoryBytes = history.Frames, history.Bytes
		snapshot.HistoryVideo, snapshot.HistoryAudio, snapshot.HistoryKeyframes = history.Video, history.Audio, history.Keyframes
	}
	return snapshot
}

// VideoContinuity returns the monotonic capture time of the first decodable
// picture after the latest reconnect or video loss. It changes before any
// picture from the new decode chain is published.
func (s *RTSPSource) VideoContinuity() time.Time {
	if s.stats.state.Load() == streaming && !s.stats.connected.Load().IsZero() {
		return s.stats.videoBoundary.Load()
	}
	return time.Time{}
}

func (s *RTSPSource) VideoSize() (int, int) {
	if current := s.stats.video.Load(); current != nil {
		return current.Width, current.Height
	}
	return 0, 0
}

// The source owns the only connection worker. Transitions are coalesced in
// Changes; always consult Active again, including after the idle timer fires.
func (s *RTSPSource) runOnDemand(ctx context.Context) error {
	for ctx.Err() == nil {
		s.stats.state.Store(idle)
		for !s.Fanout.Active() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-s.Fanout.Changes():
			}
		}
		pullCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- s.pull(pullCtx) }()
		s.waitIdle(ctx)
		cancel()
		if err := <-done; err != context.Canceled {
			return err
		}
	}
	return ctx.Err()
}

func (s *RTSPSource) waitIdle(ctx context.Context) {
	var timeout <-chan time.Time
	for {
		if s.Fanout.Active() {
			timeout = nil
		} else if timeout == nil {
			timeout = time.After(s.IdleTimeout)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.Fanout.Changes():
		case <-timeout:
			if !s.Fanout.Active() {
				return
			}
			timeout = nil
		}
	}
}

type videoSequence struct {
	started bool
	ssrc    uint32
	next    uint16
}

func (v *videoSequence) gap(pkt *rtp.Packet) bool {
	gap := v.started && (pkt.SSRC != v.ssrc || pkt.SequenceNumber != v.next)
	v.started = true
	v.ssrc = pkt.SSRC
	v.next = pkt.SequenceNumber + 1
	return gap
}
