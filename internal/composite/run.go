//go:build !lite && !liteweb

package composite

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

// Check uses the same cached FFmpeg encoder check as ordinary renditions.
func Check() error { return filter.Check(config.Filter{ID: "composite"}) }

func (s *Source) transition(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.State = state
	s.connected = time.Time{}
	if state == "waiting_keyframe" {
		s.connected = time.Now()
	}
	if state == "retrying" {
		s.stats.Retries++
	}
}

// Run shares one worker and a single subscription to each camera across
// all outputs. An idle or queued grid holds no input sessions.
func (s *Source) Run(ctx context.Context, cfg config.Composite, inputs map[string]*media.Fanout, limiter *filter.Limiter) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		slog.Error("Invalid composite", "error", err)
		return
	}
	defer s.transition("idle")
	delay := time.Second
	for ctx.Err() == nil {
		if !s.output.Active() {
			s.transition("idle")
			delay = time.Second
			select {
			case <-ctx.Done():
				return
			case <-s.output.Changes():
				continue
			}
		}
		started := time.Now()
		err := s.serve(ctx, cfg, inputs, limiter)
		if ctx.Err() != nil || err == nil {
			continue
		}
		s.transition("retrying")
		if time.Since(started) > 30*time.Second {
			delay = time.Second
		}
		slog.Warn("Composite stopped, retrying", "source", s.stats.ID, "error", err, "delay", delay)
		select {
		case <-ctx.Done():
			return
		case <-s.output.Changes():
		case <-time.After(delay):
			delay = min(15*time.Second, 2*delay)
		}
	}
}

func (s *Source) serve(parent context.Context, cfg config.Composite, inputs map[string]*media.Fanout, limiter *filter.Limiter) error {
	s.transition("connecting")
	ready, release := limiter.Reserve()
	defer release()
	for ready != nil && s.output.Active() {
		select {
		case <-parent.Done():
			return nil
		case <-s.output.Changes():
		case <-ready:
			ready = nil
		}
	}
	if parent.Err() != nil || !s.output.Active() {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s.transition("waiting_keyframe")
	done := make(chan error, 1)
	go func() { done <- s.compose(ctx, cfg, inputs, limiter) }()
	defer s.output.Flush()
	for s.output.Active() {
		select {
		case <-parent.Done():
			<-done
			return nil
		case <-s.output.Changes():
		case err := <-done:
			return err
		}
	}
	cancel()
	<-done
	return nil
}

type picture struct {
	index int
	unit  media.AccessUnit
}

// uniqueSources preserves first-occurrence order so one decoder track can
// feed several independent tile transforms through FFmpeg split filters.
func uniqueSources(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique
}

// The camera fanouts already own bounded queues. Feed a single writer via
// an unbuffered channel, preserving the decoder order within each source.
func (s *Source) compose(parent context.Context, cfg config.Composite, inputs map[string]*media.Fanout, limiter *filter.Limiter) error {
	ctx, cancel := context.WithCancelCause(parent)
	frames := make(chan picture)
	var readers sync.WaitGroup
	defer func() {
		cancel(nil)
		readers.Wait()
	}()
	sources := uniqueSources(cfg.Sources)
	tracks, _ := compositeTracks(cfg)
	audioIndex := -1
	if cfg.AudioSource != "" {
		for index, id := range sources {
			if id == cfg.AudioSource {
				audioIndex = index
				break
			}
		}
		if audioIndex < 0 {
			return errors.New("composite audio source is unavailable")
		}
	}
	for sourceIndex, id := range sources {
		feed := inputs[id]
		if feed == nil || feed == s.output {
			return errors.New("composite camera unavailable")
		}
		sub, ok := feed.SubscribeUnits(ctx)
		if !ok {
			return errors.New("composite camera session limit reached")
		}
		readers.Go(func() {
			defer sub.Stop()
			delays := newDelayBuffer(tracks, id)
			for f := range sub.Frames(ctx) {
				u := *f.Unit
				if u.IsVideo() {
					u.Discontinuity = u.Discontinuity || f.Discontinuity || f.RecoveryRequired
				} else {
					if sourceIndex != audioIndex || !u.IsAudio() || u.Discontinuity || f.Discontinuity || f.RecoveryRequired {
						// Audio loss does not invalidate video decode state. Drop the
						// affected audio unit and keep the composite worker running.
						continue
					}
				}
				if u.Received.IsZero() {
					u.Received = time.Now()
				}
				var err error
				if u.IsVideo() {
					err = delays.push(ctx, frames, u)
				} else {
					err = forwardPicture(ctx, frames, sourceIndex, u)
				}
				if err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	var pending picture
	var lastRestart time.Time
	for ctx.Err() == nil {
		first, err := initialPictures(ctx, frames, tracks, inputs, pending)
		if err != nil {
			return err
		}
		pending = picture{}
		audioCodec := media.Codec("")
		if cfg.AudioSource != "" {
			var rate, channels int
			audioCodec, rate, channels = inputs[cfg.AudioSource].AudioFormat()
			if audioCodec != "" && audioCodec != media.CodecG711A && audioCodec != media.CodecG711U {
				return errors.New("composite audio source must be G.711 A-law or μ-law")
			}
			if audioCodec != "" && (rate != 8000 || channels != 1) {
				return errors.New("composite audio source must be 8 kHz mono G.711")
			}
		}
		err = s.encode(ctx, cfg, first, frames, audioIndex, audioCodec, &pending)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if !errors.Is(err, errDiscontinuity) || time.Since(lastRestart) < time.Second {
			return err
		}
		// Reuse the recovery IDR and the camera subscriptions. If another
		// rendition is waiting, give up the worker slot at this boundary.
		if limiter.ShouldYield() {
			return nil
		}
		lastRestart = time.Now()
		s.output.Flush()
		s.transition("waiting_keyframe")
		requested := make(map[string]struct{}, len(sources))
		for i, track := range tracks {
			id := track.source
			if i != pending.index || !pending.unit.Random {
				if _, ok := requested[id]; !ok {
					inputs[id].RequestKeyframe()
					requested[id] = struct{}{}
				}
			}
		}
	}
	return ctx.Err()
}
