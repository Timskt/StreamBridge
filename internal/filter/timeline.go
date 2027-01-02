//go:build !lite && !liteweb

package filter

import (
	"errors"
	"sync"
	"time"

	"streambridge/internal/media"
)

const latencyLimit = 2 * time.Second

var errBehind = errors.New("encoder exceeded live latency limit")

type stamp struct {
	pts      int64
	received time.Time
}

// Input and output pipes run concurrently. Keep only timestamp metadata for
// video, and a bounded queue of original G.711 packets for the encoder delay.
type timeline struct {
	adaptive       bool
	mu             sync.Mutex
	mux            *media.ProgramMuxer
	screen         *screen
	offset         int64
	rate, channels int
	audioCodec     media.Codec
	clip           *clipAudio
	cameraAfter    int64
	cameraMuted    bool
	firstPTS       int64
	playback       videoProgress
	unlinkVideo    func()
	motionEpoch    uint64
	motionStart    int64
	motionEnd      int64
	stamps         []stamp
	audio          []media.AccessUnit
	audioBytes     int
	lastPTS        int64
	lastOutput     time.Time
}

func (t *timeline) track(unit media.AccessUnit) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.stamps) >= 256 || len(t.stamps) > 4 && unit.Received.Sub(t.stamps[0].received) > latencyLimit && unit.DTS90k-t.stamps[0].pts > 180000 {
		return errBehind
	}
	t.stamps = append(t.stamps, stamp{unit.PTS90k, unit.Received})
	return nil
}

func (t *timeline) video(unit media.AccessUnit) error {
	t.mu.Lock()
	var cleanup func()
	defer func() {
		t.mu.Unlock()
		if cleanup != nil {
			cleanup()
		}
	}()
	now := time.Now()
	pts := t.firstPTS + unit.PTS90k
	// Match the displayed picture (including reordered B pictures) back to
	// the source's exact 90 kHz stamp after FLV millisecond quantization.
	inputCount := len(t.stamps)
	stamps := t.stamps[:0]
	for _, s := range t.stamps {
		if s.pts > pts+180 {
			stamps = append(stamps, s)
		} else if s.pts >= pts-180 {
			unit.PTS90k = s.pts
			unit.Received = s.received
		}
	}
	t.stamps = stamps
	if unit.Received.IsZero() {
		return errors.New("encoded picture outside source timeline")
	}
	if len(stamps) > 4 && now.Sub(unit.Received) > latencyLimit {
		return errBehind
	}
	unit.DTS90k = unit.PTS90k
	unit.Discontinuity = t.lastOutput.IsZero()
	if unit.Discontinuity && !unit.Random || !unit.Discontinuity && unit.PTS90k <= t.lastPTS {
		return errors.New("invalid encoder start or non-increasing PTS")
	}
	if err := t.drainAudio(now, unit.PTS90k); err != nil {
		return err
	}
	if err := t.publish(unit); err != nil {
		return err
	}
	if unit.Discontinuity {
		now = time.Now() // Include the first fanout write in startup timing.
	}
	skipped := 0
	if t.adaptive {
		skipped = inputCount - len(stamps) - 1
	}
	t.screen.processing.published(unit.Received, now, skipped, unit.Discontinuity)
	if t.playback.epoch != 0 {
		t.playback.completed = unit.PTS90k >= t.playback.end
		if unit.Discontinuity || t.playback.completed {
			t.screen.processing.reportVideo(t.playback)
		}
		if t.playback.completed {
			t.playback = videoProgress{}
			cleanup, t.unlinkVideo = t.unlinkVideo, nil
		}
	}
	if t.motionEpoch != 0 && (unit.Discontinuity || unit.PTS90k >= t.motionEnd) {
		complete := unit.PTS90k >= t.motionEnd
		t.screen.processing.reportMotion(t.motionEpoch, t.motionStart, complete)
		if complete {
			t.motionEpoch = 0
		}
	}
	t.lastPTS, t.lastOutput = unit.PTS90k, now
	return t.drainAudio(now, unit.PTS90k)
}

func (t *timeline) sound(unit media.AccessUnit) error {
	if unit.Codec != t.audioCodec || unit.PTS90k < t.firstPTS || len(unit.Payload) == 0 || len(unit.Payload) > 65536 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if (t.clip == nil || t.clip.mix == nil) && (t.cameraMuted || unit.PTS90k < t.cameraAfter) {
		return nil
	}
	for len(t.audio) > 0 && (len(t.audio) >= 256 || t.audioBytes+len(unit.Payload) > 512<<10 || unit.PTS90k-t.audio[0].PTS90k > 180000) {
		t.pop()
	}
	t.audio = append(t.audio, unit)
	t.audioBytes += len(unit.Payload)
	now := time.Now()
	return t.drainAudio(now, t.playhead(now))
}

func (t *timeline) playhead(now time.Time) int64 {
	// Advance between video frames, including 1 FPS sources, without
	// following a stalled camera indefinitely or releasing a large burst.
	advance := min(now.Sub(t.lastOutput), latencyLimit)
	return t.lastPTS + advance.Milliseconds()*90
}

func (t *timeline) pop() {
	t.audioBytes -= len(t.audio[0].Payload)
	t.audio[0] = media.AccessUnit{}
	t.audio = t.audio[1:]
}

func (t *timeline) drainAudio(now time.Time, through int64) error {
	if t.lastOutput.IsZero() {
		return nil
	}
	if t.clip != nil {
		if err := t.drainClip(now, through); err != nil || t.clip != nil {
			return err
		}
	}
	if t.lastPTS < t.cameraAfter {
		return nil
	}
	// The first IDR can itself trigger the next scene. The camera's audio
	// clock may start a fraction of a packet later, so release its first
	// 20 ms window with that picture, preserving the exact source timestamps.
	// A mute or soundtrack interval must still end on its own boundary.
	if t.lastPTS == t.firstPTS && t.cameraAfter == t.firstPTS {
		through = max(through, t.firstPTS+packetTicks-1)
	}
	for len(t.audio) > 0 && t.audio[0].PTS90k <= through {
		a := t.audio[0]
		t.pop()
		if t.cameraMuted || a.PTS90k < t.cameraAfter || through-a.PTS90k > 18000 || now.Sub(a.Received) > latencyLimit {
			continue
		}
		if err := t.publish(a); err != nil {
			return err
		}
	}
	return nil
}

func (t *timeline) publish(unit media.AccessUnit) error {
	s := t.screen
	s.mu.Lock()
	defer s.mu.Unlock()
	if unit.IsVideo() {
		if unit.Discontinuity {
			info, err := inspect(unit, videoInfo{})
			if err != nil {
				return err
			}
			if s.width != info.width || s.height != info.height {
				s.placeholder = media.AccessUnit{}
				s.width, s.height = info.width, info.height
			}
			// Compare in the muxer's millisecond timebase. A resumed IDR can
			// be a few RTP ticks ahead of the last black frame but have the
			// same PES DTS. Keep both tracks on the new IDR's offset.
			if last, ok := s.output.LastPTS(); ok && media.MillisecondsFrom90k(last) >= media.MillisecondsFrom90k(unit.PTS90k) {
				step := max(int64(90), min(time.Since(s.lastFrame).Milliseconds(), 1000)*90)
				t.offset = last + step - unit.PTS90k
			}
			s.output.Flush()
			s.output.SetAudioFormat(t.audioCodec, t.rate, t.channels)
			s.blank = false
		}
		s.lastFrame = time.Now()
	}
	unit.PTS90k += t.offset
	unit.DTS90k += t.offset
	return s.send(unit, t.mux)
}
