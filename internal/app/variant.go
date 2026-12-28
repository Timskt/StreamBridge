package app

import (
	"context"
	"maps"
	"reflect"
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
	output         *media.Fanout
	spec           config.Filter // configured template, without temporary detections
	applied        config.Filter
	detections     *detectionState
	director       *directorState
	animationClock *filter.AnimationClock
	processing     filter.Processing
	priorPTS       int64
	hadPTS         bool
	ctx            context.Context
	cancel         context.CancelFunc
	stop           context.CancelFunc
	done           chan struct{}
}

func (v *variant) processingStatus() filter.ProcessingStatus {
	return v.processing.Snapshot()
}

func newVariant(in *input) *variant {
	ctx, cancel := context.WithCancel(in.ctx)
	return &variant{ctx: ctx, cancel: cancel, output: newFanout(in.cfg, true)}
}

func (v *variant) apply(spec config.Filter, source *media.Fanout, limiter *filter.Limiter) error {
	if v.done != nil && reflect.DeepEqual(v.spec, spec) {
		return nil
	}
	if err := v.reconfigureDirector(spec); err != nil {
		return err
	}
	v.discardDetections()
	specChanged := !reflect.DeepEqual(v.spec, spec)
	if spec.HasAnimatedLayers() {
		if v.animationClock == nil {
			v.animationClock = filter.NewAnimationClock()
		}
	} else {
		v.animationClock = nil
	}
	v.spec = spec
	updated := v.effectiveSpec(time.Now())
	if !reflect.DeepEqual(v.applied, updated) {
		v.restart(updated, source, limiter, specChanged)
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
