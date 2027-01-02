//go:build !lite && !liteweb

// Package virtualsource turns a local image or video into a shared live input.
package virtualsource

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

const (
	idle uint32 = iota
	queued
	connecting
	waitingKeyframe
	streaming
	retrying
	ended
	scheduled
)

// The source decoder and downstream filters can depend on one another. Give
// asset playback independent admission so a waiting downstream filter cannot
// occupy the slot needed by its input.
var workers = make(chan struct{}, 2)

type Source struct {
	config          config.Source
	spec            config.VirtualSource
	generation      uint64
	output          *media.Fanout
	history         *media.HistoryRing
	audio           media.Codec
	state           atomic.Uint32
	pid             atomic.Int64
	starts          atomic.Uint64
	copyStarts      atomic.Uint64
	viewers         *viewerGroup
	private         bool
	retries         atomic.Uint64
	frames          atomic.Uint64
	bytes           atomic.Uint64
	pts             atomic.Int64
	maxGap          atomic.Int64
	connected       status.Instant
	lastFrame       status.Instant
	lastAirtime     atomic.Pointer[status.ProgramAirtime]
	boundary        status.Instant
	video           atomic.Pointer[status.Video]
	lastPTS         int64 // owned by the single sequential live worker
	nextAudioPTS    int64
	programBlanked  bool
	programLimited  bool
	plainFileOnAir  bool // last program picture came from an unrestricted file
	autoBackup      atomic.Bool
	progress        atomic.Int64 // next resume frame or the advance origin, published only after actual program output
	programStart    time.Time
	skipped         atomic.Uint64
	control         transport
	inputs          liveInputs
	programFilters  programFilters
	conditions      *programConditions
	programPosition atomic.Int64
}

func New(c config.Source, generation uint64, output *media.Fanout, history *media.HistoryRing) *Source {
	s := &Source{config: c, generation: generation, output: output, history: history}
	s.control.wake = make(chan struct{}, 1)
	if c.VirtualSource != nil {
		s.spec = c.VirtualSource.WithDefaults()
		s.conditions = newProgramConditions(s.spec.Playlist)
	}
	if slices.ContainsFunc(s.spec.Playlist, func(item config.VirtualItem) bool { return item.RateLimit != nil && !item.Disabled }) {
		s.control.rate = &programRate{}
	}
	if s.spec.Clock == "viewer" {
		s.viewers = &viewerGroup{}
	} else if !c.Disabled {
		s.control.access.revision = rand.Text()
	}
	s.audio = programAudio(s.spec.Audio)
	output.SetAudioFormat(s.audio, 8000, 1)
	return s
}

func programAudio(name string) media.Codec {
	switch name {
	case "g711a":
		return media.CodecG711A
	case "g711u":
		return media.CodecG711U
	}
	return ""
}

func (s *Source) videoCodec() media.Codec {
	if s.spec.VideoCodec == "h265" {
		return media.CodecH265
	}
	return media.CodecH264
}

// Run supervises one demand-driven worker. A subscription which reserves
// capacity without consuming media does not start playback.
func (s *Source) Run(ctx context.Context) error {
	defer s.updateTrial(nil)
	if s.conditions != nil {
		defer s.conditions.close()
	}
	defer func() {
		s.control.mu.Lock()
		s.control.access = programControl{}
		s.control.mu.Unlock()
	}()
	if err := s.spec.Validate(); err != nil {
		return err
	}
	if s.viewers != nil {
		// Private sessions start via NewViewer, never by subscribing to
		// the channel's shared fanout or viewing its status.
		<-ctx.Done()
		s.viewers.close()
		return ctx.Err()
	}
	s.supervise(ctx)
	return ctx.Err()
}

func (s *Source) supervise(ctx context.Context) {
	idleFor := time.Duration(s.config.IdleTimeoutSecs) * time.Second
	if idleFor <= 0 {
		idleFor = 10 * time.Second
	}
	if s.spec.Clock == "resume" || s.spec.Clock == "advance" || s.spec.Clock == "wall" {
		// These clocks can rejoin from a cursor or time origin. They do
		// not require idle encoder work to preserve the timeline.
		idleFor = 0
	}
	if s.spec.Clock == "wall" {
		s.programStart, _ = time.Parse(time.RFC3339, s.spec.StartAt)
	}
	defer s.state.Store(idle)
	for ctx.Err() == nil {
		for !s.output.Active() {
			// The last viewer may have left during a command handoff, before
			// a worker ever owned the pending one-shot. Recheck under the
			// command lock to preserve requests from a new audience.
			s.control.mu.Lock()
			if s.output.Active() {
				s.control.mu.Unlock()
				break
			}
			if s.control.desired.insert != nil {
				s.control.desired.insert = nil
				s.control.access.invalidate()
			}
			if s.control.rate != nil && s.spec.Clock == "shared" && !s.control.desired.held() && !s.control.desired.pending {
				s.control.rate.current = programOccurrence{}
			}
			s.state.Store(idle)
			s.control.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-s.output.Changes():
			}
		}
		if s.private {
			// PLAY/ACK owns this worker until transport cancellation or
			// EOF. There is no shared idle or command loop to supervise.
			s.runWorker(ctx, playbackRequest{})
			s.waitFinalPicture(ctx)
			return
		}
		workerCtx, cancel := context.WithCancel(ctx)
		request := s.beginPlayback()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.runWorker(workerCtx, request)
		}()
		s.waitIdle(workerCtx, idleFor, done)
		cancel()
		<-done
	}
}

func (s *Source) waitIdle(ctx context.Context, delay time.Duration, done <-chan struct{}) {
	var timer *time.Timer
	var deadline <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if s.output.Active() {
			if deadline != nil {
				timer.Stop()
				deadline = nil
			}
		} else if deadline == nil {
			if delay == 0 {
				return
			}
			if timer == nil {
				timer = time.NewTimer(delay)
			} else {
				timer.Reset(delay)
			}
			deadline = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-s.control.wake:
			return
		case <-done:
			// A deliberate stop retains the ended state while there are
			// viewers. A new subscription after the last one leaves can
			// start immediately, without waiting an additional idle grace.
			done = nil
			delay = 0
			if !s.output.Active() {
				return
			}
		case <-s.output.Changes():
		case <-deadline:
			if !s.output.Active() {
				return
			}
			deadline = nil
		}
	}
}

func (s *Source) runWorker(ctx context.Context, request playbackRequest) {
	if request.insert != nil {
		defer func() {
			// A one-shot insert must not play again when a new viewer
			// arrives after idle cancellation or a failed preparation.
			if request.insert != nil {
				s.finishInsertion(&request)
			}
		}()
	}
	minimum, maximum := s.config.Reconnect.MinDelay, s.config.Reconnect.MaxDelay
	if minimum <= 0 {
		minimum = time.Second
	}
	if maximum < minimum {
		maximum = max(30*time.Second, minimum)
	}
	delay := minimum
	for ctx.Err() == nil {
		if s.spec.Clock == "wall" && time.Now().Before(s.programStart) {
			s.state.Store(scheduled)
			// Do not reserve an encoding slot or open assets before airtime.
			if !waitForProgramTime(ctx, s.programStart, nil) {
				return
			}
			request.airtime = newAirtime(s.programStart)
			continue
		}
		before := s.frames.Load()
		err := s.runAdmitted(ctx, &request)
		if ctx.Err() != nil || errors.Is(err, errProgramSuperseded) {
			return
		}
		if errors.Is(err, errPlaybackEnded) {
			s.acknowledgePlayback(request.revision)
			s.state.Store(ended)
			return
		}
		if standby, ok := err.(*programWait); ok {
			s.state.Store(scheduled)
			if !waitForProgramTime(ctx, standby.next, standby.changed) {
				return
			}
			request.airtime = newAirtime(standby.next)
			request.paused = false
			request.pending = s.spec.Clock != "wall" && s.spec.Clock != "advance"
			request.at = standby.at
			continue
		}
		request.airtime = nil
		if s.frames.Load() > before {
			request.pending = false
		}
		s.retries.Add(1)
		s.state.Store(retrying)
		if s.frames.Load()-before >= uint64(max(s.spec.FPS, 1))*5 {
			delay = minimum
		}
		slog.Warn("Local media source failed", "source", s.config.ID, "error", err, "retry_after", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay += min(delay, maximum-delay)
	}
}

func (s *Source) runAdmitted(ctx context.Context, request *playbackRequest) error {
	if !s.private {
		s.state.Store(queued)
		if !tryPlaybackPermit(ctx) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case workers <- struct{}{}:
			}
		}
		defer func() { <-workers }()
	}
	if request.airtime != nil {
		request.airtime.admitted = time.Now()
	}
	s.state.Store(connecting)
	err := s.runOnce(ctx, request)
	s.connected.Store(time.Time{})
	// Leave the final black IDR queued for a paused or ended channel.
	if _, waiting := err.(*programWait); !waiting && !errors.Is(err, errPlaybackEnded) {
		s.output.Flush()
	}
	return err
}

func (s *Source) VideoSize() (int, int) {
	if v := s.video.Load(); v != nil {
		return v.Width, v.Height
	}
	return s.spec.Width, s.spec.Height
}

func (s *Source) VideoContinuity() time.Time {
	if s.state.Load() == streaming && !s.connected.Load().IsZero() {
		return s.boundary.Load()
	}
	return time.Time{}
}

// PID and Starts describe the live encoder. Transient metadata probes and
// normalization are bounded by the same worker admission.
func (s *Source) PID() int       { return int(s.pid.Load()) }
func (s *Source) Starts() uint64 { return s.starts.Load() }

var states = [...]string{"idle", "queued", "connecting", "waiting_keyframe", "streaming", "retrying", "ended", "scheduled"}

func (s *Source) ProgramStatus(op ProgramOperator) (string, *status.VirtualProgram) {
	if s.viewers != nil {
		snapshot := s.Snapshot()
		return snapshot.State, snapshot.VirtualProgram
	}
	current := s.programStatus(op)
	return states[s.state.Load()], &current
}

func (s *Source) Snapshot() status.Source {
	now := time.Now()
	last, connected := int64(-1), int64(0)
	if frame := s.lastFrame.Load(); !frame.IsZero() {
		last = max(0, int64(now.Sub(frame)/time.Second))
	}
	start := s.connected.Load()
	if !start.IsZero() {
		connected = max(0, int64(now.Sub(start)/time.Second))
	}
	video := status.Video{Codec: string(s.videoCodec()), Width: s.spec.Width, Height: s.spec.Height, Depth: 8}
	if current := s.video.Load(); current != nil {
		video = *current
	}
	history := s.history.Stats()
	current := s.programStatus(ProgramOperator{})
	result := status.Source{
		VirtualProgram: &current, Connection: start,
		ID: s.config.ID, State: states[s.state.Load()], Video: video, LastFrameSeconds: last,
		Flow: status.Flow{Generation: s.generation, VideoFrames: s.frames.Load(), Bytes: s.bytes.Load(),
			PTS90k: s.pts.Load(), ConnectedSeconds: connected},
		MaxInputGapMS: s.maxGap.Load(), Retries: s.retries.Load(), Overflows: s.output.Overflows(),
		OversizedFrames: s.output.OversizedFrames(), OversizedAccessUnits: s.output.RejectedOversizedUnits(),
		PSQueue: s.output.PSQueueStats(), AUQueue: s.output.AUQueueStats(),
		HistoryFrames: history.Frames, HistoryBytes: history.Bytes, HistoryVideo: history.Video,
		HistoryAudio: history.Audio, HistoryKeyframes: history.Keyframes,
	}
	if s.viewers != nil {
		s.viewers.snapshot(&result)
	}
	return result
}

func (s *Source) recordVideo(unit media.AccessUnit, previousIDR *uint64) {
	frames := s.frames.Add(1)
	s.pts.Store(unit.PTS90k)
	// The first picture after an idle or retry boundary starts a new
	// timing interval. The preceding offline time is not a frame stall.
	if previous := s.lastFrame.Load(); !unit.Discontinuity && !previous.IsZero() {
		gap := unit.Received.Sub(previous).Milliseconds()
		if gap > s.maxGap.Load() {
			s.maxGap.Store(gap)
		}
	}
	s.lastFrame.Store(unit.Received)
	if !unit.Random {
		return
	}
	video := status.Video{Codec: string(unit.Codec), Width: s.spec.Width, Height: s.spec.Height, Depth: 8}
	if *previousIDR != 0 && !unit.Discontinuity {
		video.GOP = frames - *previousIDR
	}
	*previousIDR = frames
	if unit.Codec == media.CodecH265 && len(unit.NALUs) > 1 {
		var sps h265.SPS
		if sps.Unmarshal(unit.NALUs[1]) == nil {
			video.CodecParameter = media.VideoCodecParameter(unit.Codec, unit.NALUs[1])
			video.Width, video.Height, video.Depth = sps.Width(), sps.Height(), sps.BitDepthLumaMinus8+8
			video.Profile, video.Level = sps.ProfileTierLevel.GeneralProfileIdc, sps.ProfileTierLevel.GeneralLevelIdc
		}
	} else if unit.Codec == media.CodecH264 && len(unit.NALUs) > 0 {
		var sps h264.SPS
		if sps.Unmarshal(unit.NALUs[0]) == nil {
			video.CodecParameter = media.VideoCodecParameter(unit.Codec, unit.NALUs[0])
			video.Width, video.Height, video.Depth = sps.Width(), sps.Height(), sps.BitDepthLumaMinus8+8
			video.Profile, video.Level = sps.ProfileIdc, sps.LevelIdc
		}
	}
	s.video.Store(&video)
}

var errMediaClock = errors.New("local media produced invalid or stalled timestamps")

// errPlaybackEnded is a deliberate end of a finite virtual program. It must
// not enter reconnect backoff, which would silently turn a stop action into a
// loop and keep an idle encoder alive.
var errPlaybackEnded = errors.New("virtual playback ended")
