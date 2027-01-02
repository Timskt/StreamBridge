package app

import (
	"strings"

	"streambridge/internal/media"
)

// CurrentSnapshotUnits verifies that a one-shot decode did not outlive a
// source or rendition change. It looks up existing fanouts without creating
// a subscription or starting an encoder.
func (g *Gateway) CurrentSnapshotUnits(stream string, sub media.Subscriber, generation uint32) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	name, suffix, virtual := strings.Cut(stream, "#")
	filtered := false
	if !virtual {
		name, suffix, filtered = strings.Cut(stream, "/")
	}
	in := g.inputs[name]
	if in == nil || in.cfg.Disabled || in.ctx.Err() != nil {
		return false
	}
	fanout := in.source.Fanout
	if virtual || filtered {
		var v *variant
		if virtual {
			in.virtualMu.RLock()
			v = in.virtuals[suffix]
			in.virtualMu.RUnlock()
		} else {
			v = in.variants[suffix]
		}
		if v == nil || v.ctx.Err() != nil {
			return false
		}
		fanout = v.output
	}
	return sub.BelongsTo(fanout) && sub.CurrentGeneration(generation)
}
