package app

import (
	"context"
	"errors"
	"sync"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/virtualsource"
)

var (
	ErrPreviewCapacity          = errors.New("no spare encoding capacity for preview")
	ErrPreviewSourceUnavailable = errors.New("filter preview source unavailable")
	ErrPreviewFilterInvalid     = errors.New("filter preview configuration invalid")
	ErrPreviewBusy              = errors.New("a filter preview is already active for this gateway")
	ErrPreviewUnsupported       = errors.New("filter previews require the Standard edition")
)

var filterPreviewSlots = struct {
	sync.Mutex
	active map[*Gateway]struct{}
}{active: make(map[*Gateway]struct{})}

func reserveFilterPreview(gateway *Gateway) bool {
	filterPreviewSlots.Lock()
	defer filterPreviewSlots.Unlock()
	if _, exists := filterPreviewSlots.active[gateway]; exists {
		return false
	}
	filterPreviewSlots.active[gateway] = struct{}{}
	return true
}

func releaseFilterPreview(gateway *Gateway) {
	filterPreviewSlots.Lock()
	delete(filterPreviewSlots.active, gateway)
	filterPreviewSlots.Unlock()
}

// Called under g.mu. A preview cannot occupy the last encoder slot while
// its own input needs that slot to supply the first frame.
func (g *Gateway) filterDependencyLimited(in *input) bool {
	if g.cfg == nil || g.cfg.FilterMaxWorkers == 0 {
		return false
	}
	if in.composite != nil {
		return true
	}
	for id, filterID := range in.cfg.VirtualSource.LiveInputs() {
		if upstream := g.inputs[id]; filterID != "" || upstream != nil && upstream.composite != nil {
			return true
		}
	}
	return false
}

// ReserveBackgroundEncoding uses the revocable preview slot for disposable
// work. Live encoders and CPU pressure can cancel it before claiming capacity.
func (g *Gateway) ReserveBackgroundEncoding(cancel context.CancelFunc) (func(), bool) {
	if g == nil {
		return func() {}, true
	}
	g.mu.Lock()
	limiter := g.filterLimiter
	g.mu.Unlock()
	return limiter.TryPreview(cancel)
}

// PreviewWithFilter starts one temporary rendition for a browser preview.
func (g *Gateway) PreviewWithFilter(ctx context.Context, sourceID string, spec config.Filter) (media.Subscriber, error) {
	return g.PreviewDraftFilter(ctx, sourceID, spec, [32]byte{})
}

// PreviewDraftFilter shares a camera directly. For a virtual program the
// edit uses a separate clock, optionally paired with the original side of
// the same editor's comparison. Neither draft becomes a persistent variant.
// Stop cancels and joins the worker. Closing the request context or removing
// the source also releases the slot.
func (g *Gateway) PreviewDraftFilter(ctx context.Context, sourceID string, spec config.Filter, pair [32]byte) (media.Subscriber, error) {
	if g == nil || Lite || LiteWeb {
		return media.Subscriber{}, ErrPreviewUnsupported
	}
	if ctx == nil || ctx.Err() != nil || sourceID == "" {
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	if err := config.ValidateFilter(spec); err != nil {
		return media.Subscriber{}, errors.Join(ErrPreviewFilterInvalid, err)
	}
	g.mu.Lock()
	in := g.inputs[sourceID]
	if in == nil || in.cfg.Disabled || in.source == nil || in.source.Fanout == nil || in.source.Fanout.HasViewerFactory() || in.ctx == nil || in.ctx.Err() != nil {
		g.mu.Unlock()
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	if g.filterDependencyLimited(in) {
		g.mu.Unlock()
		return media.Subscriber{}, ErrPreviewCapacity
	}
	source, sourceContext, sourceConfig := in.source.Fanout, in.ctx, in.cfg
	limiter := g.filterLimiter
	g.mu.Unlock()
	if !reserveFilterPreview(g) {
		return media.Subscriber{}, ErrPreviewBusy
	}
	// Avoid probing FFmpeg and opening assets when live workers are already
	// busy. TryPreview rechecks admission after validation, without holding
	// an encoding slot while probing media.
	capacity := limiter.Snapshot()
	if capacity.CPUBusy || capacity.Waiting > 0 || (capacity.Max > 0 && capacity.Active >= capacity.Max) {
		releaseFilterPreview(g)
		return media.Subscriber{}, ErrPreviewCapacity
	}
	if err := filter.Check(spec); err != nil {
		releaseFilterPreview(g)
		return media.Subscriber{}, errors.Join(ErrPreviewFilterInvalid, err)
	}
	if ctx.Err() != nil || sourceContext.Err() != nil {
		releaseFilterPreview(g)
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	output := newFanout(sourceConfig, true)
	previewContext, cancel := context.WithCancel(ctx)
	outputSubscriber, ok := output.Reserve(previewContext)
	if !ok {
		cancel()
		releaseFilterPreview(g)
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	release, admitted := limiter.TryPreview(cancel)
	if !admitted {
		cancel()
		outputSubscriber.Stop()
		releaseFilterPreview(g)
		return media.Subscriber{}, ErrPreviewCapacity
	}
	var stopTrial func()
	if in.virtual != nil {
		var err error
		source, sourceContext, stopTrial, err = in.virtual.TrialInput(sourceContext, pair, false)
		if err != nil {
			cancel()
			outputSubscriber.Stop()
			release()
			releaseFilterPreview(g)
			return media.Subscriber{}, trialInputError(err)
		}
	}
	outputSubscriber.Start()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		defer cancel()
		defer release()
		if stopTrial != nil {
			defer stopTrial()
		}
		filter.Run(previewContext, spec, source, output)
	}()

	var stopOnce sync.Once
	var callbackMu sync.Mutex
	var stopPreviewContext, stopSourceContext func() bool
	stopOutput := outputSubscriber.Stop
	stop := func() {
		stopOnce.Do(func() {
			callbackMu.Lock()
			stopPreviewCallback, stopSourceCallback := stopPreviewContext, stopSourceContext
			callbackMu.Unlock()
			if stopPreviewCallback != nil {
				stopPreviewCallback()
			}
			if stopSourceCallback != nil {
				stopSourceCallback()
			}
			cancel()
			stopOutput()
			<-workerDone
			releaseFilterPreview(g)
		})
	}
	callbackMu.Lock()
	stopSourceContext = context.AfterFunc(sourceContext, cancel)
	stopPreviewContext = context.AfterFunc(previewContext, stop)
	callbackMu.Unlock()
	outputSubscriber.Stop = stop
	return outputSubscriber, nil
}

func trialInputError(err error) error {
	if errors.Is(err, virtualsource.ErrViewerCapacity) {
		return ErrPreviewCapacity
	}
	return ErrPreviewSourceUnavailable
}

// PreviewDraftOriginal is the reference side of an editor comparison. Never
// fall back to the on-air channel on trial exhaustion or a stale pairing.
func (g *Gateway) PreviewDraftOriginal(ctx context.Context, sourceID string, pair [32]byte) (media.Subscriber, error) {
	if g == nil || Lite || LiteWeb {
		return media.Subscriber{}, ErrPreviewUnsupported
	}
	if ctx == nil || ctx.Err() != nil || pair == [32]byte{} {
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	g.mu.Lock()
	in := g.inputs[sourceID]
	if in == nil || in.cfg.Disabled || in.ctx.Err() != nil {
		g.mu.Unlock()
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	if in.virtual == nil {
		sub, ok := g.subscribeLocked(sourceID, false, true)
		g.mu.Unlock()
		if !ok {
			return media.Subscriber{}, ErrPreviewSourceUnavailable
		}
		return sub, nil
	}
	if g.filterDependencyLimited(in) || g.filterLimiter.Snapshot().CPUBusy {
		g.mu.Unlock()
		return media.Subscriber{}, ErrPreviewCapacity
	}
	g.mu.Unlock()
	out, lifetime, release, err := in.virtual.TrialInput(in.ctx, pair, true)
	if err != nil {
		return media.Subscriber{}, trialInputError(err)
	}
	sub, ok := out.Reserve(lifetime)
	if !ok {
		release()
		return media.Subscriber{}, ErrPreviewCapacity
	}
	sub.Start()
	stop := sub.Stop
	closeTrial := func() { stop(); release() }
	detach := context.AfterFunc(ctx, closeTrial)
	sub.Stop = func() { detach(); closeTrial() }
	return sub, nil
}
