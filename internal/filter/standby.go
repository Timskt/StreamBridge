//go:build !lite && !liteweb

package filter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// A screen survives encoder restarts for as long as the rendition has viewers.
// Only encoded pictures and synthetic black IDRs can reach this output.
type screen struct {
	adaptive             bool // Owned by the worker, reset on idle.
	processing           *Processing
	limiter              *Limiter
	output               *media.Fanout
	sceneStart           time.Time
	animationClock       *AnimationClock
	mu                   sync.Mutex
	lastFrame, lastInput time.Time
	width, height        int
	blank                bool
	placeholder          media.AccessUnit
}

func (s *screen) inputAt(received time.Time) {
	s.mu.Lock()
	s.lastInput = received
	s.mu.Unlock()
}

func (s *screen) untilStandby(timeout time.Duration) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.blank {
		return 0, true
	}
	last := s.lastFrame
	if s.lastInput.After(last) {
		last = s.lastInput
	}
	return timeout - time.Since(last), false
}

func (s *screen) showStandby(ctx context.Context, spec config.Filter, input *media.Fanout, timeout time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.blank && (time.Since(s.lastFrame) < timeout || time.Since(s.lastInput) < timeout) {
		return nil
	}
	if len(s.placeholder.NALUs) == 0 {
		width, height := s.width, s.height
		if width == 0 || height == 0 {
			var err error
			width, height, err = dimensions(640, 360, spec.Width, spec.Height)
			if err != nil {
				return err
			}
		}
		idle, err := blackFrame(ctx, width, height)
		if err != nil {
			return err
		}
		s.placeholder = idle
	}
	if ctx.Err() != nil || !s.output.Active() {
		return nil
	}
	audio, rate, channels := input.AudioFormat()
	if spec.Mute {
		audio = ""
	}
	mux, err := media.NewProgramMuxer(media.CodecH264, audio)
	if err != nil {
		return err
	}
	if !s.blank {
		s.output.SetAudioFormat(audio, rate, channels)
		input.RequestKeyframe()
	}
	u := s.placeholder
	u.Placeholder = true
	u.Discontinuity = !s.blank
	u.Received = time.Now()
	if last, ok := s.output.LastPTS(); ok {
		step := int64(90000)
		if !s.blank {
			step = max(step, time.Since(s.lastFrame).Milliseconds()*90)
		}
		u.PTS90k = last + step
		u.DTS90k = u.PTS90k
	}
	s.blank, s.lastFrame = true, u.Received
	s.processing.transition("standby")
	return s.send(u, mux)
}

func (s *screen) send(u media.AccessUnit, mux *media.ProgramMuxer) error {
	if err := s.output.PublishUnit(u); err != nil {
		return err
	}
	if s.output.PSActive() {
		return mux.MuxAndPublish(u, s.output)
	}
	return nil
}

// Use a single, bounded, silent offline encode on first outage. The standby
// loop reuses the immutable SPS/PPS/IDR without running a decoder or encoder.
func blackFrame(parent context.Context, width, height int) (media.AccessUnit, error) {
	var u media.AccessUnit
	path, err := executable()
	if err != nil {
		return u, err
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", fmt.Sprintf("color=c=black:s=%dx%d:r=1:d=1", width, height),
		"-frames:v", "1", "-an", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "1", "-bf", "0", "-pix_fmt", "yuv420p", "-f", "h264", "pipe:1")
	cmd.Env = childEnv()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return u, errors.New("placeholder pipe unavailable")
	}
	if cmd.Start() != nil {
		return u, errors.New("cannot start FFmpeg for placeholder")
	}
	data, err := io.ReadAll(io.LimitReader(out, h264.MaxAccessUnitSize+1))
	if err != nil || len(data) > h264.MaxAccessUnitSize {
		cancel()
	}
	var nalus h264.AnnexB
	if cmd.Wait() != nil || err != nil || nalus.Unmarshal(data) != nil || len(nalus) < 3 || nalus[0][0]&31 != 7 || nalus[1][0]&31 != 8 || !h264.IsRandomAccess(nalus) {
		return u, errors.New("cannot generate placeholder, check FFmpeg lavfi and libx264 support")
	}
	return media.AccessUnit{Codec: media.CodecH264, NALUs: nalus, Random: true}, nil
}
