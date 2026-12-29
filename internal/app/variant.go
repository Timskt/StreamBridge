package app

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

func newFanout(c config.Source, queueFromPublish bool) *media.Fanout {
	return media.NewLimitedFanout(media.Limits{
		QueueSize: c.QueueSize, QueueBytes: c.QueueMaxKiB * 1024,
		MaxAge: time.Duration(c.QueueMaxMS) * time.Millisecond, MaxSessions: c.MaxSessions,
		QueueFromPublish: queueFromPublish,
	})
}

// Keep the output fanout alive across edits. Only its single producer is
// replaced. A failed filter never acquires a path to the unfiltered output.
type variant struct {
	output            *media.Fanout
	spec              config.Filter // configured template, without temporary detections
	applied           config.Filter
	detections        *detectionState
	previewDetections *previewDetectionState
	director          *directorState
	appearances       map[string]*appearanceState
	appearanceEpoch   uint64
	appearanceWatch   *appearanceWatcher
	appearanceWindows []*config.ScheduleMatcher
	animationClock    *filter.AnimationClock
	processing        filter.Processing
	priorPTS          int64
	hadPTS            bool
	ctx               context.Context
	cancel            context.CancelFunc
	stop              context.CancelFunc
	done              chan struct{}
}

func (v *variant) processingStatus() filter.ProcessingStatus {
	return v.processing.Snapshot()
}

func newVariant(in *input) *variant {
	ctx, cancel := context.WithCancel(in.ctx)
	return &variant{ctx: ctx, cancel: cancel, output: newFanout(in.cfg, true)}
}

// Group names belong to the layer editor and never change the encoded image.
// A variable selects the writer of a JSON asset. The encoder only reads the
// file and its display selector. Exclude the writer from the render spec so
// rebinding neither restarts FFmpeg nor resets active detections or animation.
// Clone only modified paths: the gateway still needs the original bindings.
func renderSpec(spec config.Filter) config.Filter {
	strip := func(layers []config.FilterLayer) ([]config.FilterLayer, bool) {
		changed := false
		for i, layer := range layers {
			hasBinding := layer.Data != nil && layer.Data.Variable != ""
			if layer.Group == "" && !hasBinding {
				continue
			}
			if !changed {
				layers = slices.Clone(layers)
				changed = true
			}
			layers[i].Group = ""
			if !hasBinding {
				continue
			}
			selector := *layer.Data
			selector.Variable = ""
			layers[i].Data = &selector
		}
		return layers, changed
	}
	spec.Layers, _ = strip(spec.Layers)
	cloned := false
	for i, scene := range spec.Scenes {
		if layers, changed := strip(scene.Layers); changed {
			if !cloned {
				spec.Scenes = slices.Clone(spec.Scenes)
				cloned = true
			}
			spec.Scenes[i].Layers = layers
		}
	}
	cloned = false
	for i, scene := range spec.DirectorScenes {
		if layers, changed := strip(scene.Layers); changed {
			if !cloned {
				spec.DirectorScenes = slices.Clone(spec.DirectorScenes)
				cloned = true
			}
			spec.DirectorScenes[i].Layers = layers
		}
	}
	return spec
}

func (v *variant) apply(g *Gateway, in *input, spec config.Filter) error {
	spec = renderSpec(spec)
	specChanged := !reflect.DeepEqual(v.spec, spec)
	if v.done != nil && !specChanged {
		return nil
	}
	if err := v.reconfigureDirector(spec); err != nil {
		return err
	}
	v.discardDetections()
	if spec.HasAnimatedLayers() {
		if v.animationClock == nil {
			v.animationClock = filter.NewAnimationClock()
		}
	} else {
		v.animationClock = nil
	}
	now := time.Now()
	if err := v.configureAppearances(spec, now); err != nil {
		return err
	}
	v.spec = spec
	if v.director != nil {
		v.refreshDirector(g, in, now)
		return nil
	}
	updated := v.effectiveSpec(now)
	if v.done == nil || !reflect.DeepEqual(v.applied, updated) {
		v.restart(updated, in.source.Fanout, g.filterLimiter, specChanged)
	}
	return nil
}

func (v *variant) restart(spec config.Filter, source *media.Fanout, limiter *filter.Limiter, resetAnimation bool) {
	if v.done != nil {
		v.stop()
		<-v.done
		v.output.Flush()
	}
	if resetAnimation && v.animationClock != nil {
		v.animationClock.Reset()
	}
	v.priorPTS, v.hadPTS = v.output.LastPTS()
	v.applied = spec
	clock := v.animationClock
	ctx, stop := context.WithCancel(v.ctx)
	v.stop, v.done = stop, make(chan struct{})
	go func() {
		defer close(v.done)
		v.processing.RunLimitedWithClock(ctx, spec, source, v.output, limiter, clock)
	}()
}

func (v *variant) close() {
	v.discardDetections()
	v.discardDirector()
	v.stopAppearanceWatch()
	v.cancel()
	if v.done != nil {
		<-v.done
	}
}

func (i *input) wait() {
	i.virtualMu.RLock()
	virtuals := maps.Clone(i.virtuals)
	i.virtualMu.RUnlock()
	for _, v := range i.variants {
		v.close()
	}
	for _, v := range virtuals {
		v.close()
	}
	<-i.done
}

func (i *input) closeSRTOutputs() {
	for _, output := range i.srtOutputs {
		output.Close()
	}
}

func (i *input) closeWHIPOutputs() {
	for _, output := range i.whipOutputs {
		output.Close()
	}
}

func (i *input) closeRecorder() {
	if i.recorder != nil {
		i.recorder.Close()
		i.recorder = nil
	}
	for _, recorder := range i.virtualRecorders {
		recorder.Close()
	}
	i.virtualRecorders = nil
}
