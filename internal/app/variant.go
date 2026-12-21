package app

import (
	"context"
	"reflect"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

func newFanout(c config.Source) *media.Fanout {
	return media.NewLimitedFanout(media.Limits{
		QueueSize: c.QueueSize, QueueBytes: c.QueueMaxKiB * 1024,
		MaxAge: time.Duration(c.QueueMaxMS) * time.Millisecond, MaxSessions: c.MaxSessions,
	})
}

// Keep the output fanout alive across edits. Only its single producer is
// replaced. A failed filter never acquires a path to the unfiltered output.
type variant struct {
	output *media.Fanout
	spec   config.Filter
	ctx    context.Context
	cancel context.CancelFunc
	stop   context.CancelFunc
	done   chan struct{}
}

func newVariant(in *input) *variant {
	ctx, cancel := context.WithCancel(in.ctx)
	return &variant{ctx: ctx, cancel: cancel, output: newFanout(in.cfg)}
}

func (v *variant) apply(spec config.Filter, source *media.Fanout) {
	if v.done != nil {
		if reflect.DeepEqual(v.spec, spec) {
			return
		}
		v.stop()
		<-v.done
		v.output.Flush()
	}
	ctx, stop := context.WithCancel(v.ctx)
	v.spec, v.stop, v.done = spec, stop, make(chan struct{})
	go func() {
		defer close(v.done)
		filter.Run(ctx, spec, source, v.output)
	}()
}

func (v *variant) close() {
	v.cancel()
	if v.done != nil {
		<-v.done
	}
}

func (i *input) wait() {
	for _, v := range i.variants {
		v.close()
	}
	<-i.done
}
