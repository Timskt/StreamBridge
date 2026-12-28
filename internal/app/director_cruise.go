//go:build !lite && !liteweb

package app

import (
	"slices"
	"strings"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

type DigitalCruiseStatus struct {
	Preset          string     `json:"preset"`
	Position        int        `json:"position"`
	Total           int        `json:"total"`
	IntervalSeconds int        `json:"interval_seconds"`
	Paused          bool       `json:"paused"`
	NextChange      *time.Time `json:"next_change,omitempty"`
}

// The route is the background scene for a single variant. Foreground
// activations retain their own priority, cooldown, lifetime and cancellation.
// Gateway.mu protects its cursor and the shared Director deadline timer.
type digitalCruiseState struct {
	route config.DigitalCruise
	index int
	next  time.Time
}

func (c *digitalCruiseState) preset() string { return c.route.Presets[c.index] }

func (c *digitalCruiseState) status() *DigitalCruiseStatus {
	status := &DigitalCruiseStatus{Preset: c.preset(), Position: c.index + 1, Total: len(c.route.Presets),
		IntervalSeconds: c.route.IntervalSeconds, Paused: c.next.IsZero()}
	if next := c.next; !next.IsZero() {
		status.NextChange = &next
	}
	return status
}

func (c *digitalCruiseState) suppressed(current automation.DirectorSnapshot) bool {
	// Never duplicate the same configured scene in the background and overlay.
	return current.Scene != nil || slices.ContainsFunc(current.Overlays, func(overlay automation.DirectorActivation) bool {
		return overlay.SceneID == c.preset()
	})
}

func (d *directorState) advanceCruise(now time.Time, current automation.DirectorSnapshot) {
	c := d.cruise
	if c.suppressed(current) {
		if !c.next.IsZero() {
			c.next = time.Time{}
			d.record(DirectorEvent{Time: now, Action: "cruise_pause", Scene: c.preset(), Result: "applied"})
		}
		return
	}
	interval := time.Duration(c.route.IntervalSeconds) * time.Second
	if c.next.IsZero() {
		c.next = now.Add(interval)
		d.record(DirectorEvent{Time: now, Action: "cruise_resume", Scene: c.preset(), Result: "applied"})
	} else if !now.Before(c.next) {
		// Skip missed deadlines after suspend rather than emitting a burst of
		// stale transitions and repeatedly restarting the same encoder.
		steps := 1 + now.Sub(c.next)/interval
		c.index = (c.index + int(steps%time.Duration(len(c.route.Presets)))) % len(c.route.Presets)
		c.next = now.Add(interval - now.Sub(c.next)%interval)
		if c.suppressed(current) {
			c.next = time.Time{}
		}
		d.record(DirectorEvent{Time: now, Action: "cruise_step", Scene: c.preset(), Result: "applied"})
	}
}

// Reconcile only after all routes, including the virtual variants, have been
// installed. Editing unrelated settings preserves both cursor and deadline.
func (g *Gateway) syncDigitalCruises(now time.Time) error {
	routes := make(map[*variant]config.DigitalCruise, len(g.cfg.DigitalCruises))
	for _, route := range g.cfg.DigitalCruises {
		if !route.Enabled {
			continue
		}
		sourceID, channel, virtual := strings.Cut(route.Source, "#")
		in := g.inputs[sourceID]
		if in == nil {
			continue
		}
		v := in.variants[route.Filter]
		if virtual {
			v = in.virtuals[channel]
		}
		if v != nil {
			routes[v] = route
		}
	}
	for _, in := range g.inputs {
		for _, variants := range []map[string]*variant{in.variants, in.virtuals} {
			for _, v := range variants {
				route, enabled := routes[v]
				if !enabled && (v.director == nil || v.director.cruise == nil) {
					continue
				}
				if v.director == nil {
					engine, err := automation.NewDirector(automation.DirectorLimits{MaxActions: 32, MaxOverlays: 8})
					if err != nil {
						return err
					}
					v.director = &directorState{engine: engine}
				}
				d := v.director
				if !enabled {
					d.record(DirectorEvent{Time: now, Action: "cruise_stop", Scene: d.cruise.preset(), Result: "applied"})
					d.cruise = nil
				} else if c := d.cruise; c == nil || c.route.Filter != route.Filter || c.route.IntervalSeconds != route.IntervalSeconds || !slices.Equal(c.route.Presets, route.Presets) {
					d.cruise = &digitalCruiseState{route: route, next: now.Add(time.Duration(route.IntervalSeconds) * time.Second)}
					d.record(DirectorEvent{Time: now, Action: "cruise_start", Scene: d.cruise.preset(), Result: "applied"})
				}
				v.refreshDirector(g, in, now)
			}
		}
	}
	return nil
}
