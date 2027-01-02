//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

const maxMediaLag = 500 * time.Millisecond

// One integer frame grid for clip seeking, status and return points. Splitting
// whole seconds avoids overflowing the nanosecond product on long loops.
func frameTime(number int64, fps int) time.Duration {
	rate := int64(fps)
	return time.Duration(number/rate)*time.Second + time.Duration(number%rate)*time.Second/time.Duration(rate)
}

// Durations are differences between points on the grid, truncated to ns.
func frameCount(interval time.Duration, fps int) int64 {
	return (int64(interval)*int64(fps) + int64(fps) - 1) / int64(time.Second)
}

func (s *Source) recordProgramPicture(part encodingPart, number int64, first, black bool) {
	if part.insert != nil {
		part.insert.position.Store(int64(frameTime(number, s.spec.FPS)))
	} else if !part.frozen {
		elapsed := frameTime(number, s.spec.FPS)
		s.programPosition.Store(int64(part.programAt + elapsed))
		if s.spec.Clock == "resume" {
			next := frameTime(number+1, s.spec.FPS)
			if !part.nativeLoop {
				next = min(part.length, next)
			}
			s.progress.Store(int64(part.programAt + next))
		} else if first && s.spec.Clock == "advance" {
			s.progress.Store(s.programStart.UnixNano())
		}
	}
	if first {
		s.programBlanked = black
		s.programLimited = part.window != nil || part.item.RateLimit != nil || part.item.Condition != nil || part.item.Source == "" && part.item.Filter != ""
		s.plainFileOnAir = part.file != "" && !part.frozen && !s.programLimited
		s.acknowledgePlayback(part.revision)
	}
}

// liveClock belongs to one encoder. Pacing the synchronous pipe reader bounds
// read-ahead without a second media queue. Audio and video share the same
// origin while their individual timestamps advance independently.
type liveClock struct {
	source       *Source
	muxer        *media.ProgramMuxer
	timer        *time.Timer
	wallOrigin   time.Time
	mediaOrigin  int64
	offset       int64
	last         [2]int64
	seen         [2]bool
	previousIDR  uint64
	continuation bool
	fps          int
	deadline     time.Time
	window       *config.VirtualWindow
	feed         *media.Fanout
	generation   uint32
}

func (c *liveClock) accept(ctx context.Context, unit media.AccessUnit, part *encodingPart) error {
	video := unit.IsVideo()
	first := c.wallOrigin.IsZero()
	if first && (!video || !unit.Random) {
		return nil
	}
	size := unit.Size()
	if size > media.MaxAccessUnitSize {
		return media.ErrAccessUnitTooLarge
	}
	s := c.source
	if first {
		// Both readers require parameter sets on every IDR. Keep the
		// first boundary self-contained for late subscribers and RTSP/PS.
		now := time.Now()
		c.wallOrigin = now
		c.mediaOrigin = unit.DTS90k
		if previous := s.lastFrame.Load(); !previous.IsZero() {
			step := 90000 / int64(c.fps)
			c.offset = max(s.lastPTS+1, s.pts.Load()+step, s.nextAudioPTS)
			if c.continuation {
				if next := previous.Add(mediaDuration(step)); next.After(now) {
					c.wallOrigin = next
				}
			}
		}
		unit.Discontinuity = !c.continuation
	}
	relative := unit.DTS90k - c.mediaOrigin
	track := 0
	if !video {
		track = 1
		if relative < 0 && !c.seen[track] {
			return nil
		}
	}
	if relative < 0 || c.seen[track] && relative <= c.last[track] {
		return errMediaClock
	}
	wait := time.Until(c.wallOrigin.Add(mediaDuration(relative)))
	if wait < -maxMediaLag || wait > mediaTimeout {
		return errMediaClock
	}
	if wait > 0 {
		if c.timer == nil {
			c.timer = time.NewTimer(wait)
		} else {
			c.timer.Reset(wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.last[track], c.seen[track] = relative, true
	unit.Received = time.Now()
	if !c.deadline.IsZero() && !unit.Received.Before(c.deadline) || c.window != nil && !c.window.ActiveAt(unit.Received) {
		return errProgramWindowChanged
	}
	unit.PTS90k += c.offset - c.mediaOrigin
	unit.DTS90k = relative + c.offset
	if c.feed != nil {
		if !s.inputs.acquire(ctx, c.feed, c.generation) {
			return errLiveInputChanged
		}
		defer s.inputs.release(c.feed)
	}
	if part != nil && part.itemIndex != 0 && part.item.Source == "" && len(s.spec.Playlist) != 0 {
		if !s.programFilters.admit(ctx) {
			return context.Cause(ctx)
		}
		defer s.programFilters.mu.Unlock()
	}
	if s.conditions != nil {
		if err := s.conditions.admit(ctx); err != nil {
			return err
		}
		defer s.conditions.mu.Unlock()
	}
	if first {
		if part != nil && part.item.RateLimit != nil {
			if err := s.recordProgramStart(part, unit.Received); err != nil {
				return err
			}
		}
		if !c.continuation {
			s.boundary.Store(unit.Received)
			s.connected.Store(unit.Received)
		}
		s.state.Store(streaming)
	}
	s.history.Add(unit)
	if err := s.output.PublishUnit(unit); err != nil {
		return err
	}
	if s.output.PSActive() {
		if err := c.muxer.MuxAndPublish(unit, s.output); err != nil {
			return err
		}
	}
	s.lastPTS = max(s.lastPTS, unit.PTS90k)
	s.bytes.Add(uint64(size))
	if video {
		s.recordVideo(unit, &c.previousIDR)
		if first && part != nil && part.airtime != nil {
			s.lastAirtime.Store(part.airtime.picture(part.itemIndex))
		}
	} else {
		// Passthrough and synthesized tracks are all 8 kHz mono G.711.
		// A deadline can end on a partial video interval. The first audio
		// packet of the replacement must not overlap the last old packet.
		s.nextAudioPTS = unit.PTS90k + int64(len(unit.Payload))*90000/8000
	}
	return nil
}

func mediaDuration(ticks int64) time.Duration {
	// Convert whole seconds separately so the intermediate multiplication
	// does not overflow on a long-running channel.
	return time.Duration(ticks/90000)*time.Second + time.Duration(ticks%90000)*time.Second/90000
}

func (c *liveClock) close() {
	if c.timer != nil {
		c.timer.Stop()
	}
}
