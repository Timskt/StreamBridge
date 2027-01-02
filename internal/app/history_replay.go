package app

import "context"

// HistoryReplayContext expires when a source is replaced or a new privacy
// policy invalidates already cloned content. The source owns the generation.
func (g *Gateway) HistoryReplayContext(id string) context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[id]
	if in == nil || in.source == nil || in.source.History == nil {
		return nil
	}
	parent := in.ctx
	if parent == nil {
		parent = context.Background()
	}
	return in.source.History.ReplayContext(parent)
}
