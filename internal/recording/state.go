//go:build !lite && !liteweb

package recording

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"streambridge/internal/media"
)

type runState struct {
	recorder *Recorder
	input    *media.Fanout

	muxer      *media.ProgramMuxer
	videoCodec media.Codec
	audioCodec media.Codec
	generation uint32
	recovering bool

	ring      []chunk
	ringBytes int64

	loopFile      *openFile
	loopStarted   time.Time
	event         *eventWriter
	eventPending  bool
	eventDeadline time.Time

	used       int64
	completed  []diskFile
	active     map[*openFile]struct{}
	staleFiles int
}

func newRunState(recorder *Recorder) (runState, error) {
	files, err := scanDirectory(recorder.cfg.Directory)
	if err != nil {
		return runState{}, err
	}
	s := runState{recorder: recorder, input: recorder.input, active: make(map[*openFile]struct{})}
	for _, file := range files {
		s.used += file.size
		if file.final {
			s.completed = append(s.completed, file)
		} else {
			s.staleFiles++
		}
	}
	sort.Slice(s.completed, func(i, j int) bool {
		return s.completed[i].modTime.Before(s.completed[j].modTime)
	})
	if s.used > recorder.cfg.MaxBytes || len(s.completed)+s.staleFiles > recorder.cfg.MaxFiles {
		return runState{}, errors.New("existing recordings exceed configured disk quota")
	}
	return s, nil
}

func (s *runState) trigger(now time.Time) {
	if s.recorder.cfg.EventPostDuration == 0 {
		s.recorder.report(errors.New("event recording is disabled"))
		return
	}
	// A privacy change can invalidate the pre-roll while the replacement
	// encoder is still starting. There may be no new frame to signal it yet.
	if current := s.input.Generation(); current != s.generation {
		s.resetOnDiscontinuity()
		s.generation = current
	}
	deadline := now.Add(s.recorder.cfg.EventPostDuration)
	if s.event != nil || s.eventPending {
		if deadline.After(s.eventDeadline) {
			s.eventDeadline = deadline
		}
		return
	}
	s.eventDeadline = deadline
	index := s.preRollStart(now)
	if index < 0 {
		s.eventPending = true
		return
	}
	if err := s.beginEvent(index); err != nil {
		s.recorder.increment(&s.recorder.stats.FailedEvents)
		s.recorder.report(err)
	}
}

func (s *runState) expireEvent(now time.Time) {
	if s.event == nil && !s.eventPending {
		return
	}
	if now.Before(s.eventDeadline) {
		return
	}
	if s.eventPending {
		s.eventPending = false
		s.recorder.increment(&s.recorder.stats.FailedEvents)
		s.recorder.report(errors.New("event expired before a decodable keyframe arrived"))
		return
	}
	if err := s.finishEvent(true); err != nil {
		s.recorder.report(err)
	}
}

func (s *runState) stale(sub media.Subscriber, frame media.PSFrame) bool {
	if sub.Superseded(frame) {
		return true
	}
	if !sub.Expired(frame) {
		return false
	}
	// A G.711 loss on its own does not break video. Preserve a pre-existing
	// video recovery signal carried by an audio packet.
	if !s.recovering && (!frame.Unit.IsAudio() || frame.Discontinuity || frame.RecoveryRequired) {
		s.recovering = true
		s.recorder.increment(&s.recorder.stats.QueueOverflows)
		s.recorder.report(errors.New("recording input queue expired media; waiting for a decodable keyframe"))
		s.input.RequestKeyframe()
	}
	return true
}

func (s *runState) push(sub media.Subscriber, frame media.PSFrame, now time.Time) {
	if frame.Unit == nil || s.stale(sub, frame) {
		return
	}
	unit := *frame.Unit
	if s.recovering {
		if !isDecodableKeyframe(unit) {
			return
		}
		frame.Discontinuity = true
	}
	if unit.Received.IsZero() {
		unit.Received = now
	}
	loop, event := s.loopFile, s.event
	s.expireEvent(unit.Received)
	if frame.Discontinuity || unit.Discontinuity || frame.Generation() != s.generation {
		s.resetOnDiscontinuity()
		s.generation = frame.Generation()
	}
	if !unit.IsVideo() && !unit.IsAudio() {
		return
	}
	if unit.IsAudio() && s.videoCodec == "" {
		return
	}
	video := s.videoCodec
	audio := s.input.AudioCodec()
	if audio != "" && audio != media.CodecG711A && audio != media.CodecG711U {
		audio = ""
	}
	if unit.IsVideo() {
		video = unit.Codec
	}
	if unit.IsAudio() {
		audio = unit.Codec
	}
	if s.muxer != nil && (video != s.videoCodec || audio != s.audioCodec) {
		s.resetOnDiscontinuity()
	}
	key := unit.IsVideo() && frame.Random && isDecodableKeyframe(unit)
	if s.loopFile != nil && key && unit.Received.Sub(s.loopStarted) >= s.recorder.cfg.SegmentDuration {
		if err := s.finishLoop(true); err != nil {
			s.recorder.report(err)
		}
	}
	// Sync may have outlived this rendition or the entire queue budget.
	// Recheck the held frame before accepting it into pre-roll or a new file.
	if (loop != s.loopFile || event != s.event) && s.stale(sub, frame) {
		return
	}
	s.recovering = false
	if s.muxer == nil && unit.IsVideo() {
		video = unit.Codec
		s.videoCodec, s.audioCodec = video, audio
		muxer, err := media.NewProgramMuxer(video, audio)
		if err != nil {
			s.recorder.report(fmt.Errorf("create recording PS muxer: %w", err))
			return
		}
		s.muxer = muxer
	}
	if s.muxer == nil {
		return
	}
	frames, err := s.muxer.Mux(unit)
	if err != nil {
		s.resetOnDiscontinuity()
		s.recorder.report(fmt.Errorf("mux recording access unit: %w", err))
		return
	}
	for _, packet := range frames {
		if len(packet.Payload) == 0 {
			continue
		}
		part := chunk{at: unit.Received, keyframe: key, data: packet.Payload}
		s.appendRing(part)
		s.writeLoop(part)
		if s.input.Generation() != frame.Generation() {
			return
		}
		startedNow := false
		if s.eventPending && key {
			index := s.preRollStart(part.at)
			if index >= 0 {
				if err := s.beginEvent(index); err != nil {
					s.eventPending = false
					s.recorder.increment(&s.recorder.stats.FailedEvents)
					s.recorder.report(err)
				} else {
					startedNow = true
				}
			}
		}
		if s.event != nil && !startedNow {
			if err := s.writeEvent(part.data); err != nil {
				s.recorder.increment(&s.recorder.stats.FailedEvents)
				s.recorder.report(err)
				_ = s.finishEvent(false)
			}
		}
	}
}

func (s *runState) appendRing(part chunk) {
	if s.recorder.cfg.EventPostDuration == 0 {
		return
	}
	limit := s.recorder.cfg.RingBytes
	if int64(len(part.data)) > limit {
		s.ring = nil
		s.ringBytes = 0
		s.recorder.setRingBytes(0)
		s.recorder.increment(&s.recorder.stats.RingOverflows)
		s.recorder.report(errors.New("access unit exceeded the event pre-roll byte limit"))
		return
	}
	s.ring = append(s.ring, part)
	s.ringBytes += int64(len(part.data))
	cutoff := part.at.Add(-s.recorder.cfg.PreEventDuration)
	for len(s.ring) > 0 && (s.ringBytes > limit || s.ring[0].at.Before(cutoff)) {
		s.ringBytes -= int64(len(s.ring[0].data))
		s.ring[0].data = nil
		s.ring = s.ring[1:]
	}
	s.recorder.setRingBytes(s.ringBytes)
}

func (s *runState) preRollStart(now time.Time) int {
	if len(s.ring) == 0 {
		return -1
	}
	latestKey, firstInRange := -1, -1
	cutoff := now.Add(-s.recorder.cfg.PreEventDuration)
	for i, part := range s.ring {
		if !part.keyframe {
			continue
		}
		latestKey = i
		if firstInRange < 0 && !part.at.Before(cutoff) {
			firstInRange = i
		}
	}
	if firstInRange >= 0 {
		return firstInRange
	}
	return latestKey
}

func (s *runState) beginEvent(index int) error {
	file, err := s.open("event")
	if err != nil {
		return fmt.Errorf("start event recording: %w", err)
	}
	s.eventPending = false
	s.event = &eventWriter{file: file}
	for _, part := range s.ring[index:] {
		if err := s.write(file, part.data); err != nil {
			_ = s.finish(file, false)
			s.event = nil
			return fmt.Errorf("write event pre-roll: %w", err)
		}
	}
	return nil
}

func (s *runState) writeEvent(data []byte) error {
	if s.event == nil {
		return nil
	}
	if err := s.write(s.event.file, data); err != nil {
		return fmt.Errorf("write event recording: %w", err)
	}
	return nil
}

func (s *runState) finishEvent(commit bool) error {
	if s.event == nil {
		s.eventPending = false
		return nil
	}
	file := s.event.file
	s.event = nil
	s.eventPending = false
	if err := s.finish(file, commit); err != nil {
		return fmt.Errorf("finish event recording: %w", err)
	}
	return nil
}

func (s *runState) writeLoop(part chunk) {
	if s.recorder.cfg.SegmentDuration == 0 {
		return
	}
	if s.loopFile == nil {
		if !part.keyframe {
			return
		}
		file, err := s.open("loop")
		if err != nil {
			s.recorder.increment(&s.recorder.stats.FailedSegments)
			s.recorder.report(err)
			return
		}
		s.loopFile, s.loopStarted = file, part.at
	}
	if err := s.write(s.loopFile, part.data); err != nil {
		s.recorder.increment(&s.recorder.stats.FailedSegments)
		s.recorder.report(err)
		_ = s.finishLoop(false)
	}
}

func (s *runState) finishLoop(commit bool) error {
	file := s.loopFile
	s.loopFile = nil
	if err := s.finish(file, commit); err != nil {
		return fmt.Errorf("finish loop recording: %w", err)
	}
	return nil
}

func (s *runState) resetOnDiscontinuity() {
	if s.loopFile != nil {
		if err := s.finishLoop(true); err != nil {
			s.recorder.report(err)
		}
	}
	if s.event != nil {
		if err := s.finishEvent(true); err != nil {
			s.recorder.report(err)
		}
		s.recorder.report(errors.New("event recording ended on a stream discontinuity"))
	}
	s.ring = nil
	s.ringBytes = 0
	s.recorder.setRingBytes(0)
	s.muxer = nil
	s.videoCodec, s.audioCodec = "", ""
	if s.eventPending {
		deadline := time.Now().Add(s.recorder.cfg.EventPostDuration)
		if deadline.After(s.eventDeadline) {
			s.eventDeadline = deadline
		}
	}
}

func (s *runState) close() {
	if s.eventPending {
		s.recorder.increment(&s.recorder.stats.FailedEvents)
		s.recorder.report(errors.New("event recording closed before a decodable keyframe arrived"))
		s.eventPending = false
	}
	if err := s.finishLoop(true); err != nil {
		s.recorder.report(err)
	}
	if err := s.finishEvent(true); err != nil {
		s.recorder.report(err)
	}
	s.ring = nil
	s.ringBytes = 0
	s.recorder.setRingBytes(0)
}

func isDecodableKeyframe(unit media.AccessUnit) bool {
	if !unit.Random || !unit.IsVideo() {
		return false
	}
	var h264SPS, h264PPS, randomAccess bool
	var h265VPS, h265SPS, h265PPS bool
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 {
			continue
		}
		if unit.Codec == media.CodecH264 {
			switch nalu[0] & 0x1f {
			case 5:
				randomAccess = true
			case 7:
				h264SPS = true
			case 8:
				h264PPS = true
			}
		} else {
			switch nalu[0] >> 1 & 0x3f {
			case 16, 17, 18, 19, 20, 21:
				randomAccess = true
			case 32:
				h265VPS = true
			case 33:
				h265SPS = true
			case 34:
				h265PPS = true
			}
		}
	}
	if unit.Codec == media.CodecH264 {
		return randomAccess && h264SPS && h264PPS
	}
	return randomAccess && h265VPS && h265SPS && h265PPS
}
