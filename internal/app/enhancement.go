//go:build !lite && !liteweb

package app

import (
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
)

func (g *Gateway) syncEnhancementEnvironment(v *variant, spec *config.Enhancement) {
	snapshot := enhance.ReadEnvironment(spec, func(key string) ([]byte, time.Time) {
		value := g.appearanceVariables[key]
		return value.JSON, value.ExpiresAt
	})
	v.processing.SetEnhancementEnvironment(snapshot)
}

// QualityAlert observes an existing variant without subscribing, starting a
// worker or waiting for a reload. A missed reading is retried on the next poll.
func (g *Gateway) QualityAlert(source, filter string, now time.Time) enhance.QualityAlert {
	if g == nil || !g.mu.TryLock() {
		return enhance.QualityAlert{}
	}
	defer g.mu.Unlock()
	_, v := g.directorVariant(source, filter)
	if v == nil {
		return enhance.QualityAlert{}
	}
	return v.processing.QualityAlert(now)
}
