package app

import (
	"context"
	"errors"
	"sync"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

var (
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

// PreviewWithFilter starts one temporary rendition for a browser preview. It
// shares the source's encoded fanout and the normal filter worker limiter,
// without inserting the draft into gateway config or the persistent variants
// map. The returned subscriber's Stop method cancels and joins the worker.
// Closing the request context or removing the source also releases the slot.
func (g *Gateway) PreviewWithFilter(ctx context.Context, sourceID string, spec config.Filter) (media.Subscriber, error) {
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
	if in == nil || in.source == nil || in.source.Fanout == nil || in.ctx == nil || in.ctx.Err() != nil {
		g.mu.Unlock()
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	source, sourceContext, sourceConfig := in.source.Fanout, in.ctx, in.cfg
	limiter := g.filterLimiter
	g.mu.Unlock()
	if !reserveFilterPreview(g) {
		return media.Subscriber{}, ErrPreviewBusy
	}
	if err := filter.Check(spec); err != nil {
		releaseFilterPreview(g)
		return media.Subscriber{}, errors.Join(ErrPreviewFilterInvalid, err)
	}
	output := newFanout(sourceConfig)
	previewContext, cancel := context.WithCancel(ctx)
	outputSubscriber, ok := output.Reserve(previewContext)
	if !ok {
		cancel()
		releaseFilterPreview(g)
		return media.Subscriber{}, ErrPreviewSourceUnavailable
	}
	outputSubscriber.Start()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		defer cancel()
		filter.RunLimited(previewContext, spec, source, output, limiter)
	}()

	var stopOnce sync.Once
	var callbackMu sync.Mutex
	var stopPreviewContext, stopSourceContext func() bool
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
			outputSubscriber.Stop()
			<-workerDone
			releaseFilterPreview(g)
		})
	}
	callbackMu.Lock()
	stopSourceContext = context.AfterFunc(sourceContext, cancel)
	stopPreviewContext = context.AfterFunc(previewContext, stop)
	callbackMu.Unlock()
	return media.Subscriber{C: outputSubscriber.C, Start: outputSubscriber.Start, Stop: stop}, nil
}
