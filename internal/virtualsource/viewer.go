//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"sync"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

// A reservation owns a worker permit, not an open asset. Reserving before
// confirming a transport session lets the transport reject overload immediately
// and guarantees the first PLAY or ACK will not wait behind another channel.
type viewerGroup struct {
	mu      sync.Mutex
	closed  bool
	active  map[*Source]context.CancelFunc
	done    sync.WaitGroup
	retired status.Source
}

// NewViewer returns a session-specific fanout, initially dormant. Reserve an
// AU or PS subscription with the session context, then Start on PLAY or ACK.
// The caller owns the subscription and must Stop it on every terminal path.
// Canceling ctx releases capacity automatically; release also waits for cleanup.
func (s *Source) NewViewer(ctx context.Context) (*media.Fanout, func(), error) {
	group := s.viewers
	if group == nil || s.config.Disabled {
		return nil, nil, ErrViewerClock
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := s.spec.Validate(); err != nil {
		return nil, nil, err
	}
	group.mu.Lock()
	defer group.mu.Unlock()
	if group.closed {
		return nil, nil, context.Canceled
	}
	if limit := s.config.MaxSessions; limit > 0 && len(group.active) >= limit {
		return nil, nil, ErrViewerCapacity
	}
	if !tryPlaybackPermit(ctx) {
		return nil, nil, ErrViewerCapacity
	}
	cfg, spec := s.config, s.spec
	spec.Clock = "shared" // local to this one transport; no nested groups
	cfg.VirtualSource = &spec
	out := media.NewLimitedFanout(media.Limits{
		QueueSize: cfg.QueueSize, QueueBytes: cfg.QueueMaxKiB * 1024,
		MaxAge: time.Duration(cfg.QueueMaxMS) * time.Millisecond, MaxSessions: 1,
	})
	child := New(cfg, s.generation, out, nil)
	child.private = true
	if group.active == nil {
		group.active = make(map[*Source]context.CancelFunc)
		group.retired.VirtualProgram = &status.VirtualProgram{}
	}
	run, cancel := context.WithCancel(ctx)
	group.active[child] = cancel
	group.done.Add(1)
	finished := make(chan struct{})
	out.SetViewerDone(finished)
	go func() {
		defer group.done.Done()
		defer close(finished)
		child.supervise(run)
		cancel()
		final := child.Snapshot()
		final.PSQueue.QueuedFrames, final.AUQueue.QueuedFrames = 0, 0
		group.mu.Lock()
		addViewerStats(&group.retired, final)
		delete(group.active, child)
		<-workers
		group.mu.Unlock()
	}()
	return out, func() { cancel(); <-finished }, nil
}

// Allow a finite viewer's last picture to play for its complete frame period
// before signaling EOF. The encoder and temporary files are already gone.
func (s *Source) waitFinalPicture(ctx context.Context) {
	if ctx.Err() != nil || s.state.Load() != ended {
		return
	}
	wait := time.Until(s.lastFrame.Load().Add(time.Second / time.Duration(s.spec.FPS)))
	if wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (g *viewerGroup) close() {
	g.mu.Lock()
	g.closed = true
	for _, cancel := range g.active {
		cancel()
	}
	g.mu.Unlock()
	g.done.Wait()
}

// The channel exposes totals without claiming a shared PTS, PID or playback
// position. Retiring a session retains counters but no fanouts or media.
func (g *viewerGroup) snapshot(result *status.Source) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.retired.VirtualProgram != nil {
		addViewerStats(result, g.retired)
	}
	for child := range g.active {
		current := child.Snapshot()
		addViewerStats(result, current)
		if !child.output.Active() {
			result.VirtualProgram.ReservedViewers++
			continue
		}
		result.VirtualProgram.Viewers++
		if current.State == "streaming" || result.State == "idle" || current.State == "retrying" && result.State != "streaming" {
			result.State = current.State
		}
		if current.LastFrameSeconds >= 0 && (result.LastFrameSeconds < 0 || current.LastFrameSeconds < result.LastFrameSeconds) {
			result.LastFrameSeconds = current.LastFrameSeconds
			result.Video = current.Video
		}
	}
}

func addViewerStats(dst *status.Source, src status.Source) {
	dst.VideoFrames += src.VideoFrames
	dst.Bytes += src.Bytes
	dst.Retries += src.Retries
	dst.MaxInputGapMS = max(dst.MaxInputGapMS, src.MaxInputGapMS)
	dst.Overflows += src.Overflows
	dst.OversizedFrames += src.OversizedFrames
	dst.OversizedAccessUnits += src.OversizedAccessUnits
	dst.PSQueue.Accumulate(src.PSQueue)
	dst.AUQueue.Accumulate(src.AUQueue)
	dst.VirtualProgram.EncoderStarts += src.VirtualProgram.EncoderStarts
	dst.VirtualProgram.CopyStarts += src.VirtualProgram.CopyStarts
	dst.VirtualProgram.SkippedItems += src.VirtualProgram.SkippedItems
}
