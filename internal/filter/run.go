//go:build !lite && !liteweb

// Package filter runs one on-demand video encoder per source rendition.
package filter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// Run owns both the upstream subscription and the child process. A failed
// encoder never publishes unprocessed input, including during reconfiguration.
func Run(ctx context.Context, spec config.Filter, input, output *media.Fanout) {
	if err := config.ValidateFilter(spec); err != nil {
		slog.Error("Invalid filter", "error", err)
		return
	}
	delay := time.Second
	for ctx.Err() == nil {
		if !output.Active() {
			delay = time.Second
			select {
			case <-ctx.Done():
				return
			case <-output.Changes():
				continue
			}
		}
		started := time.Now()
		err := active(ctx, spec, input, output)
		if ctx.Err() != nil || !output.Active() || err == nil {
			continue
		}
		if time.Since(started) > 30*time.Second {
			delay = time.Second
		}
		slog.Warn("Filter stopped, retrying", "filter", spec.ID, "error", err, "delay", delay)
		select {
		case <-ctx.Done():
			return
		case <-output.Changes():
		case <-time.After(delay):
			delay = min(2*delay, 15*time.Second)
		}
	}
}

func active(parent context.Context, spec config.Filter, input, output *media.Fanout) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	sub, ok := input.SubscribeUnits(ctx)
	if !ok {
		return errors.New("source session limit reached")
	}
	defer sub.Stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for output.Active() {
			select {
			case <-ctx.Done():
				return
			case <-output.Changes():
			}
		}
		cancel(nil)
	}()
	defer func() { cancel(nil); <-stopped }()
	var enc *encoder
	defer func() {
		if enc != nil {
			enc.stop()
		}
	}()
	for frame := range sub.Frames(ctx) {
		u := *frame.Unit
		if u.Received.IsZero() {
			u.Received = time.Now()
		}
		if frame.Discontinuity || frame.RecoveryRequired || u.IsVideo() && enc != nil && u.Codec != enc.info.codec {
			if enc != nil {
				enc.stop()
				enc = nil
			}
		}
		if enc == nil && (!u.Random || !u.IsVideo()) {
			continue
		}
		if u.IsAudio() {
			if err := enc.timeline.sound(u); err != nil {
				return err
			}
			continue
		}
		var prior videoInfo
		if enc != nil {
			prior = enc.info
		}
		info, err := inspect(u, prior)
		if err != nil {
			return err
		}
		if enc != nil && prior != info {
			enc.stop()
			enc = nil
			if !u.Random {
				input.RequestKeyframe()
				continue
			}
		}
		if enc == nil {
			enc, err = start(ctx, cancel, spec, input, output, info, u)
			if err != nil {
				return err
			}
		}
		if err := enc.write(u); err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return err
		}
	}
	if errors.Is(context.Cause(ctx), context.Canceled) {
		return nil
	}
	return context.Cause(ctx)
}

type encoder struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	cancel   context.CancelFunc
	done     chan struct{}
	info     videoInfo
	assets   *assets
	timeline *timeline
	inputMux *media.ProgramMuxer
	firstDTS int64
}

func start(parent context.Context, abort context.CancelCauseFunc, spec config.Filter, input, output *media.Fanout, info videoInfo, first media.AccessUnit) (*encoder, error) {
	path, err := executable()
	if err != nil {
		return nil, err
	}
	assets, err := prepareAssets(spec, false)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	var running bool
	defer func() {
		if !running {
			cancel()
			assets.close()
		}
	}()
	chain, err := graph(spec, info, assets.font)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, arguments(spec, info, chain)...)
	cmd.Dir = assets.dir
	cmd.Env = childEnv()
	var diagnostic errorLog
	cmd.Stderr = &diagnostic
	audio, rate, channels := input.AudioFormat()
	if spec.Mute {
		audio = ""
	}
	outMux, err := media.NewProgramMuxerWithRate(media.CodecH264, audio, nonzero(spec.BitrateKbps, 2500)*11/10+128)
	if err != nil {
		return nil, err
	}
	inputMux, err := media.NewProgramMuxer(info.codec, "")
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start FFmpeg: %w", err)
	}
	running = true
	output.SetAudioFormat(audio, rate, channels)
	timeline := &timeline{mux: outMux, output: output, audioCodec: audio, firstPTS: first.PTS90k}
	enc := &encoder{cmd: cmd, in: in, done: make(chan struct{}), cancel: cancel, info: info, assets: assets, timeline: timeline, inputMux: inputMux, firstDTS: first.DTS90k}
	go func() {
		defer close(enc.done)
		err := readVideo(out, func(u media.AccessUnit) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return timeline.video(u)
		})
		if ctx.Err() == nil {
			abort(fmt.Errorf("FFmpeg %s: %w", diagnostic.reason(), err))
		}
	}()
	return enc, nil
}

func (e *encoder) stop() {
	e.cancel()
	<-e.done
	e.in.Close()
	e.cmd.Wait()
	e.assets.close()
}

func (e *encoder) write(u media.AccessUnit) error {
	if err := e.assets.refresh(); err != nil {
		return err
	}
	if err := e.timeline.track(u); err != nil {
		return err
	}
	u.PTS90k -= e.firstDTS
	u.DTS90k -= e.firstDTS
	frames, err := e.inputMux.Mux(u)
	if err != nil {
		return err
	}
	// The main source always publishes non-blockingly. Terminate a stuck
	// child as well, including when an anonymous Windows pipe is full.
	timeout := time.AfterFunc(latencyLimit, e.cancel)
	defer timeout.Stop()
	for _, frame := range frames {
		if _, err := e.in.Write(frame.Payload); err != nil {
			return errors.New("FFmpeg input blocked or closed")
		}
	}
	return nil
}

// Never emit raw external diagnostics. They may contain filter arguments or
// text data, and a failing decoder can produce an unbounded error stream.
type errorLog struct {
	mu   sync.Mutex
	text []byte
}

func (l *errorLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text = append(l.text, p[:min(len(p), 4096-len(l.text))]...)
	return len(p), nil
}

func (l *errorLog) reason() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, hint := range []string{"Unknown encoder", "No such filter", "Error initializing filter", "Cannot load", "No capable devices found", "Error while opening decoder", "Error initializing output stream", "Invalid data found when processing input"} {
		if bytes.Contains(l.text, []byte(hint)) {
			return hint
		}
	}
	return "video processing interrupted"
}
