//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"io"
	"os/exec"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

// A live encoder owns one input writer and a synchronous output reader. Pipe
// backpressure limits read-ahead. Killing the child unblocks both pipe ends,
// including an anonymous pipe on Windows.
func (l *liveProgram) encodeInput(ctx context.Context, cancel context.CancelCauseFunc, feed *media.Fanout, sub media.Subscriber, first livePicture) error {
	s := l.source
	u := first.unit
	width, height, err := filter.VideoDimensions(u, 0, 0)
	if err != nil {
		return errLiveUnavailable
	}
	inputMux, err := media.NewDecoderMuxer(u.Codec, width, height)
	if err != nil {
		return err
	}
	part := l.part
	part.transition.offset += frameTime(l.pictures, s.spec.FPS)
	part.liveCodec, part.length = u.Codec, 0 // Go counts the actual pictures on air.
	args := arguments(s.spec, "", assets.Metadata{}, "", false, part)
	cmd := exec.CommandContext(ctx, l.path, args...)
	cmd.Env, cmd.Stderr = ffmpeginfo.ChildEnv(), io.Discard
	cmd.WaitDelay = 250 * time.Millisecond
	in, err := cmd.StdinPipe()
	if err != nil {
		return errLiveUnavailable
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return errLiveUnavailable
	}
	if err := cmd.Start(); err != nil {
		return errLiveUnavailable
	}
	s.pid.Store(int64(cmd.Process.Pid))
	s.starts.Add(1)
	codec, rate, channels := feed.AudioFormat()
	audio := newLiveAudio(u.PTS90k, codec, rate, channels, s.audio, part.item.VolumePct)
	written := make(chan struct{})
	go func() {
		defer close(written)
		err := writeLiveInput(ctx, inputMux, in, sub, first, width, height, audio)
		cancel(err)
	}()
	defer func() {
		cancel(nil)
		_ = cmd.Wait()
		<-written
		s.pid.Store(0)
	}()
	watchdog := time.AfterFunc(mediaTimeout, func() { cancel(errMediaClock) })
	defer watchdog.Stop()
	output := l.newOutput(audio)
	output.clock.feed, output.clock.generation = feed, first.generation
	defer output.clock.close()
	err = s.readEncoded(out, "", func(u media.AccessUnit) error {
		if err := output.write(ctx, u); err != nil {
			return err
		}
		watchdog.Reset(3 * time.Second)
		return nil
	})
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return errLiveUnavailable
	}
	return err
}

func writeLiveInput(ctx context.Context, mux *media.DecoderMuxer, pipe io.Writer, sub media.Subscriber, first livePicture, width, height int, audio *liveAudio) error {
	base := first.unit.DTS90k
	firstPTS := first.unit.PTS90k
	last := base
	write := func(u media.AccessUnit) error {
		u.PTS90k -= base
		u.DTS90k -= base
		if err := mux.WriteUnit(pipe, u); err != nil {
			return errLiveUnavailable
		}
		return nil
	}
	if err := write(first.unit); err != nil {
		return err
	}
	for frame := range sub.Frames(ctx) {
		if frame.Generation() != first.generation {
			return errLiveInputChanged
		}
		if frame.Unit == nil {
			continue
		}
		u := *frame.Unit
		if u.IsAudio() {
			if audio != nil {
				audio.add(u)
			}
			continue
		}
		if u.Placeholder || frame.RecoveryRequired || u.Discontinuity || u.Codec != first.unit.Codec || u.DTS90k <= last ||
			u.DTS90k-last > int64(mediaTimeout/time.Second)*90000 {
			return errLiveUnavailable
		}
		last = u.DTS90k
		// Leading pictures from before an open-GOP random access point
		// aren't guaranteed decodable and must not shift the audio origin.
		if u.PTS90k < firstPTS {
			continue
		}
		w, h, err := filter.VideoDimensions(u, width, height)
		if err != nil || w != width || h != height {
			return errLiveUnavailable
		}
		if err := write(u); err != nil {
			return err
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return errLiveUnavailable
}
