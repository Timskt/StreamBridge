//go:build !lite && !liteweb

// Package filter runs one on-demand video encoder per source rendition.
package filter

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"slices"
	"sync"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
	"streambridge/internal/media"
)

// Run owns both the upstream subscription and the child process. A failed
// encoder never publishes unprocessed input, including during reconfiguration.
func Run(ctx context.Context, spec config.Filter, input, output *media.Fanout) {
	RunLimited(ctx, spec, input, output, nil)
}

// RunLimited admits only renditions with active viewers. Waiting templates
// hold no upstream subscription. A nil limiter preserves Run's behavior.
func RunLimited(ctx context.Context, spec config.Filter, input, output *media.Fanout, limiter *Limiter) {
	var clock *AnimationClock
	if spec.HasAnimatedLayers() {
		clock = NewAnimationClock()
	}
	RunLimitedWithClock(ctx, spec, input, output, limiter, clock)
}

// RunLimitedWithClock lets an app rendition keep its keyframe phase through
// FFmpeg process retries and input discontinuities.
func RunLimitedWithClock(ctx context.Context, spec config.Filter, input, output *media.Fanout, limiter *Limiter, clock *AnimationClock) {
	(*Processing)(nil).RunLimitedWithClock(ctx, spec, input, output, limiter, clock)
}

func (p *Processing) RunLimitedWithClock(ctx context.Context, spec config.Filter, input, output *media.Fanout, limiter *Limiter, clock *AnimationClock) {
	if p == nil && (spec.Motion != nil || slices.ContainsFunc(spec.AllLayers(), func(layer config.FilterLayer) bool { return layer.PlaybackEpoch != 0 })) {
		p = &Processing{}
	}
	defer p.transition("idle")
	plan, err := config.CompileFilter(spec)
	if err != nil {
		slog.Error("Invalid filter", "error", err)
		return
	}
	// Reconfiguration starts a new run and discards the previous deadline.
	var adaptiveUntil time.Time
	for ctx.Err() == nil {
		if !output.Active() {
			select {
			case <-ctx.Done():
				return
			case <-output.Changes():
				continue
			}
		}
		now := time.Now()
		screen := &screen{processing: p, output: output, lastFrame: now, limiter: limiter, animationClock: clock,
			adaptive: now.Before(adaptiveUntil), adaptiveUntil: adaptiveUntil}
		screen.serve(ctx, plan, input)
		adaptiveUntil = screen.adaptiveUntil
		p.transition("idle")
		if ctx.Err() == nil && !output.Active() && clock != nil {
			clock.Reset()
		}
	}
}

// One controller owns process replacement, retries and idle teardown. The
// standby ticker runs during encoder failures as well as source outages.
func (s *screen) serve(ctx context.Context, plan *config.FilterPlan, input *media.Fanout) {
	var retry, standby, scene <-chan time.Time
	var retryTimer *time.Timer
	var earliestRetry time.Time
	var pathChanged <-chan struct{}
	now := time.Now()
	spec := plan.At(now)
	if plan.Scheduled() {
		scene = nextMinute(now)
	}
	timeout := time.Duration(spec.PlaceholderSeconds) * time.Second
	var ready <-chan struct{}
	var release func()
	var sub media.Subscriber
	unsubscribe := func() {
		if sub.Stop != nil {
			sub.Stop()
			sub = media.Subscriber{}
		}
	}
	free := func() {
		unsubscribe()
		if release != nil {
			release()
			ready, release = nil, nil
		}
	}
	var done <-chan error
	var stop context.CancelFunc
	var started time.Time
	halt := func() {
		if done != nil {
			stop()
			<-done
			done = nil
		}
		s.output.Flush()
	}
	defer free()
	defer halt()
	delay := time.Second
	for ctx.Err() == nil && s.output.Active() {
		if release == nil && retry == nil {
			s.processing.transition("queued")
			ready, release = s.limiter.reserve()
		}
		if done == nil && retry == nil && ready == nil {
			if sub.C == nil {
				sub, _ = input.SubscribeRendition(ctx, s.output)
				s.processing.bind(sub.QueueMonitor())
			}
			s.processing.transition("waiting_keyframe")
			done, stop = s.startWorker(ctx, spec, input, sub)
			started = time.Now()
			if timeout > 0 && standby == nil {
				standby = time.After(timeout)
			}
		}
		select {
		case <-ready:
			ready = nil
		case <-ctx.Done():
			return
		case <-s.output.Changes():
		case <-scene:
			now := time.Now()
			scene = nextMinute(now)
			updated := plan.At(now)
			layersChanged := !slices.Equal(spec.Layers, updated.Layers)
			if !layersChanged && spec.Mute == updated.Mute && spec.DirectorAudio == updated.DirectorAudio {
				continue
			}
			spec = updated
			if retry != nil {
				retryTimer.Stop()
			}
			retry, pathChanged, delay = nil, nil, time.Second
			if done != nil {
				// Drain the old encoder and its output, but keep the single
				// upstream subscription unless a waiting template needs a turn.
				halt()
				if s.limiter.ShouldYield() {
					free()
				} else {
					s.sceneStart = now.Truncate(time.Minute)
					input.RequestKeyframe()
				}
			}
			if layersChanged {
				s.animationClock.Reset()
			}
		case err := <-done:
			stop()
			done = nil
			free()
			if ctx.Err() != nil {
				return
			}
			s.output.Flush()
			if err == nil {
				// An encoder restart yielded its slot to a queued template.
				continue
			}
			if errors.Is(err, errBehind) && s.noteOverload() {
				// Retry immediately once. Repeated failures use the normal backoff.
				input.RequestKeyframe()
				continue
			}
			if time.Since(started) > 30*time.Second {
				delay = time.Second
			}
			if delay > time.Second {
				pathChanged = input.WatchInputPath()
				earliestRetry = time.Now().Add(time.Second)
			}
			if retryTimer == nil {
				retryTimer = time.NewTimer(delay)
				defer retryTimer.Stop()
			} else {
				retryTimer.Reset(delay)
			}
			retry = retryTimer.C
			slog.Warn("Filter stopped, retrying", "filter", spec.ID, "encoder", cmp.Or(spec.Encoder, "libx264"), "error", err, "delay", delay)
			s.processing.transition("retrying")
			delay = min(2*delay, 15*time.Second)
		case <-pathChanged:
			// Shorten this wait once, never the next backoff. Rapid failovers
			// still wait a second from failure and rejoin the same FIFO queue.
			pathChanged = nil
			retryTimer.Reset(time.Until(earliestRetry))
		case <-retry:
			retry, pathChanged = nil, nil
		case <-standby:
			remaining, blank := s.untilStandby(timeout)
			if remaining > 0 {
				standby = time.After(remaining)
				continue
			}
			if !blank {
				// During backoff, creating a synthetic IDR also needs a slot.
				// If busy, defer it to the next admitted worker. Cached IDRs
				// are cheap to repeat even while awaiting admission.
				if ready != nil {
					standby = nil
					continue
				}
				if release == nil {
					ready, release = s.limiter.reserve()
					if ready != nil {
						free()
						standby = nil
						continue
					}
				}
				// A decoder waiting for dependent pictures must not continue
				// after the placeholder. Rejoin on a new upstream keyframe.
				halt()
				// The offline encoder still needs the slot, but cannot drain
				// camera packets that arrive while it prepares the first IDR.
				unsubscribe()
			}
			if err := s.showStandby(ctx, spec, input, timeout); err != nil {
				slog.Warn("Filter placeholder failed", "filter", spec.ID, "error", err)
				standby = time.After(5 * time.Second)
			} else {
				standby = time.After(time.Second)
			}
			if !blank {
				free()
			}
		}
	}
}

func nextMinute(now time.Time) <-chan time.Time {
	return time.After(time.Until(now.Truncate(time.Minute).Add(time.Minute)))
}

func (s *screen) startWorker(ctx context.Context, spec config.Filter, input *media.Fanout, sub media.Subscriber) (<-chan error, context.CancelFunc) {
	worker, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- active(worker, spec, input, sub, s) }()
	return done, stop
}

func active(parent context.Context, spec config.Filter, input *media.Fanout, sub media.Subscriber, screen *screen) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	if sub.C == nil {
		return errors.New("source session limit reached")
	}
	var enc *encoder
	lastDrops := sub.QueueStats().DroppedVideo
	stopEncoder := func(recovering bool) {
		if enc != nil {
			enc.stop()
			screen.processing.stopped(recovering)
			enc = nil
			screen.output.Flush()
		}
	}
	defer stopEncoder(false)
	for frame := range sub.Frames(ctx) {
		u := *frame.Unit
		if u.Received.IsZero() {
			u.Received = time.Now()
		}
		if enc == nil && u.Received.Before(screen.sceneStart) {
			continue // never reuse a pre-transition IDR with new privacy rules
		}
		if frame.RecoveryRequired {
			// A camera reconnect or audio loss alone must not lower video cadence.
			drops := sub.QueueStats().DroppedVideo
			if enc != nil && drops > lastDrops {
				screen.noteOverload()
			}
			lastDrops = drops
		}
		if enc != nil && (frame.Discontinuity || frame.RecoveryRequired || u.IsVideo() && u.Codec != enc.info.codec) {
			stopEncoder(true)
			if screen.limiter.ShouldYield() {
				return nil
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
			stopEncoder(true)
			if screen.limiter.ShouldYield() {
				return nil
			}
			if !u.Random {
				input.RequestKeyframe()
				continue
			}
		}
		if enc == nil {
			screen.processing.keyframe()
			enc, err = start(ctx, cancel, spec, input, screen, info, u)
			if err != nil {
				return err
			}
		}
		if spec.PlaceholderSeconds > 0 {
			screen.inputAt(u.Received)
		}
		if screen.processing != nil {
			screen.processing.input.Add(1)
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
	meter      *enhance.Controller
	cmd        *exec.Cmd
	in         io.WriteCloser
	writeTimer *time.Timer
	cancel     context.CancelFunc
	done       chan struct{}
	info       videoInfo
	assets     *assets
	timeline   *timeline
	inputMux   *media.DecoderMuxer
	firstDTS   int64
}

func start(parent context.Context, abort context.CancelCauseFunc, spec config.Filter, input *media.Fanout, screen *screen, info videoInfo, first media.AccessUnit) (*encoder, error) {
	path, err := executable()
	if err != nil {
		return nil, err
	}
	// A retained plan can outlive a finite insertion. Resolve its activation
	// before opening files on every retry, source discontinuity or new viewer.
	spec, _ = screen.processing.AfterVideo(spec)
	var progress videoProgress
	videoLayer := -1
	for i, layer := range spec.Layers {
		if layer.Type == "video" && !layer.Disabled && !layer.VideoLoop && layer.PlaybackEpoch != 0 {
			videoLayer = i
			progress = screen.processing.videoPosition(layer.PlaybackEpoch, layer.File)
			if progress.end != 0 && first.PTS90k >= progress.end {
				// The replacement source IDR skipped the endpoint. Restore the
				// protected camera without reopening the expired asset.
				spec = withoutVideo(spec, i)
				videoLayer = -1
			}
			break
		}
	}
	assets, err := prepareAssets(parent, spec, false)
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
	if len(assets.widgets) != 0 {
		if err := assets.refreshWidgets(screen.processing, time.Now()); err != nil {
			return nil, err
		}
	}
	phaseOffset := int64(0)
	if screen.animationClock != nil {
		phaseOffset = screen.animationClock.Offset(first.PTS90k)
	}
	// Arm selection before a large live picture can stall the input pipe.
	// Keeping this separate from overload history preserves immediate retry
	// and avoids carrying a high-resolution policy across a source resize.
	adaptive := screen.adaptive || int64(info.width)*int64(info.height) >= 3840*2160
	timeline := &timeline{screen: screen, firstPTS: first.PTS90k, adaptive: adaptive, playback: progress}
	if videoLayer >= 0 {
		if progress.end == 0 {
			timeline.playback.start = first.PTS90k
			timeline.playback.end = first.PTS90k + int64(assets.video.VideoDurationSeconds*90000+0.5)
		}
		assets.videoOffset = max(0, first.PTS90k-timeline.playback.start)
		name := assetName(videoLayer, spec.Layers[videoLayer])
		timeline.unlinkVideo = func() { assets.unlinkCompletedVideo(name) }
	}
	if motion := spec.Motion; motion != nil && motion.Epoch != 0 {
		timeline.motionEpoch = motion.Epoch
		timeline.motionStart = screen.processing.motionStartPTS(motion.Epoch, first.PTS90k)
		timeline.motionEnd = timeline.motionStart + int64(motion.DurationMS())*90
		assets.motionPhase = max(0, first.PTS90k-timeline.motionStart)
		if first.PTS90k >= timeline.motionEnd {
			// Report completion after publishing the protected base view. There
			// is no remaining motion to render when a gap skips its endpoint.
			spec.Motion = nil
		}
	}
	chain, err := composeLiveGraph(spec, info, assets.font, phaseOffset, adaptive, assets)
	if err != nil {
		return nil, err
	}
	if err := timeline.configureAudio(ctx, spec, assets, input); err != nil {
		return nil, err
	}
	args, err := argumentsWithAudio(spec, info, chain, timeline.clip, assets)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = assets.dir
	cmd.Env = childEnv()
	var diagnostic errorLog
	cmd.Stderr = &diagnostic
	meter := screen.processing.openEnhancement(spec.Enhancement, spec.ID)
	if meter != nil {
		if assets.reference != nil {
			meter.SetReference(*assets.reference, time.Now())
		}
		cmd.Stderr = newEnhancementProbe(meter, &diagnostic, spec.Enhancement.AutoColor)
	}
	timeline.mux, err = media.NewProgramMuxerWithRate(media.CodecH264, timeline.audioCodec, nonzero(spec.BitrateKbps, 2500)*11/10+128)
	if err != nil {
		return nil, err
	}
	newMuxer := media.NewDecoderMuxer
	if meter != nil {
		newMuxer = media.NewControlledDecoderMuxer
	}
	inputMux, err := newMuxer(info.codec, info.width, info.height)
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.New("FFmpeg input pipe unavailable")
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, errors.New("FFmpeg output pipe unavailable")
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.New("failed to start FFmpeg")
	}
	running = true
	screen.processing.started(cmd.Process.Pid, adaptive, spec.FPS)
	enc := &encoder{cmd: cmd, in: in, done: make(chan struct{}), cancel: cancel, info: info, assets: assets, timeline: timeline, inputMux: inputMux, firstDTS: first.DTS90k, meter: meter}
	var clipCodec media.Codec
	var playback sync.WaitGroup
	if timeline.clip != nil {
		clipCodec = timeline.clip.codec
		playback.Go(func() {
			if err := timeline.paceClip(ctx); err != nil {
				abort(err)
			}
		})
	}
	go func() {
		defer close(enc.done)
		defer playback.Wait()
		err := readEncoded(out, clipCodec, func(u media.AccessUnit) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if u.IsAudio() {
				return timeline.clipSound(u)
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
	e.meter.Checkpoint()
	e.assets.close()
}

func (e *encoder) write(u media.AccessUnit) error {
	if len(e.assets.widgets) != 0 {
		if err := e.assets.refreshWidgets(e.timeline.screen.processing, time.Now()); err != nil {
			return err
		}
	}
	if err := e.assets.refresh(); err != nil {
		return err
	}
	if err := e.timeline.track(u); err != nil {
		return err
	}
	u.PTS90k -= e.firstDTS
	u.DTS90k -= e.firstDTS
	// The main source always publishes non-blockingly. Terminate a stuck
	// child as well, including when an anonymous Windows pipe is full.
	// Only this worker writes. A timer that fired retires the encoder,
	// so its callback cannot cancel a subsequent successful write.
	if e.writeTimer == nil {
		e.writeTimer = time.AfterFunc(latencyLimit, e.cancel)
	} else {
		e.writeTimer.Reset(latencyLimit)
	}
	var err error
	if e.meter != nil {
		err = e.inputMux.WriteControlled(e.in, u, e.meter.Code())
	} else {
		err = e.inputMux.WriteUnit(e.in, u)
	}
	if !e.writeTimer.Stop() {
		return errBehind
	}
	if err != nil {
		return fmt.Errorf("write FFmpeg input: %w", err)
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
	for _, hint := range []string{
		"Resource temporarily unavailable", "Cannot allocate memory", "pthread_create failed",
		"Unknown encoder", "No such filter", "Error initializing filter", "Cannot load", "No capable devices found",
		"No VA display found", "Device creation failed", "Could not find a valid device", "cannot create compression session",
		"Driver does not support any RC mode compatible with selected options",
		"Error while opening decoder", "Error initializing output stream", "Invalid data found when processing input",
	} {
		if bytes.Contains(l.text, []byte(hint)) {
			return hint
		}
	}
	return "video processing interrupted"
}
