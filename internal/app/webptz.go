package app

import "streambridge/internal/control"

// WebPTZ finds the applied controller for a direct source. All camera I/O
// happens after releasing the gateway lock; retirement closes this controller.
func (g *Gateway) WebPTZ(sourceID string) (*control.WebPTZ, bool) {
	if g == nil || Lite {
		return nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[sourceID]
	if in == nil || in.cfg.Disabled || !in.cfg.ONVIF.WebControl || in.ctx.Err() != nil {
		return nil, false
	}
	controller, ok := in.control.(*control.WebPTZ)
	return controller, ok
}
