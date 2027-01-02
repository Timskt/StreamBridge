package enhance

import (
	"bytes"
	"encoding/json"
	"time"

	"streambridge/internal/config"
)

// A variable update publishes one immutable snapshot of the selected inputs.
// Only the validated adjustment, expiry and binding survive the read.
type Environment struct {
	hints [config.MaxEnhancementInputs]environmentHint
}

type environmentHint struct {
	binding config.EnhancementEnvironment
	expires time.Time
	delta   float64
	weight  int
	night   bool
}

func ReadEnvironment(e *config.Enhancement, read func(string) ([]byte, time.Time)) *Environment {
	bindings := e.EnvironmentBindings()
	if len(bindings) == 0 || len(bindings) > config.MaxEnhancementInputs {
		return nil
	}
	result := new(Environment)
	for i, binding := range bindings {
		raw, expires := read(binding.Variable)
		if len(raw) > 64 || expires.IsZero() {
			continue
		}
		result.hints[i] = parseHint(binding, bytes.TrimSpace(raw), expires)
	}
	return result
}

func parseHint(binding config.EnhancementEnvironment, raw []byte, expires time.Time) environmentHint {
	h := environmentHint{binding: binding, expires: expires}
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return h
	}
	switch binding.Kind {
	case "lux":
		var value float64
		if json.Unmarshal(raw, &value) == nil && value >= 0 && value <= 250000 {
			h.weight, h.night = 4, value <= 8
			h.delta = clamp((100-value)/1000, -0.06, 0.09)
		}
	case "daylight":
		var value bool
		if json.Unmarshal(raw, &value) == nil {
			h.weight, h.night = 2, !value
			if !value {
				h.delta = 0.08
			}
		}
	case "weather":
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return h
		}
		switch value {
		case "night", "dusk":
			h.delta, h.night = 0.08, value == "night"
		case "rain", "cloudy", "fog":
			h.delta = 0.03
		case "snow":
			h.delta = -0.04
		case "clear":
		default:
			return h
		}
		h.weight = 1
	}
	return h
}

func (c *Controller) SetEnvironment(snapshot *Environment) {
	c.mu.Lock()
	c.environment = snapshot
	c.mu.Unlock()
}

func (c *Controller) hint(now time.Time) float64 {
	s := &c.status
	bindings := c.settings.EnvironmentBindings()
	s.Environment, c.night = "image", false
	s.EnvironmentInputs = s.EnvironmentInputs[:0]
	s.EnvironmentIgnored = len(bindings)
	if len(bindings) == 0 {
		return 0
	}
	s.Environment = "fallback"
	if c.environment == nil || len(bindings) > len(c.environment.hints) {
		return 0
	}
	var weighted float64
	var weight, strongest int
	for i, binding := range bindings {
		h := &c.environment.hints[i]
		if h.binding != binding || h.weight == 0 || !now.Before(h.expires) {
			continue
		}
		// Each sensor may expire independently. Prioritize direct light
		// measurements for the categorical night signal, irrespective of order.
		if h.weight > strongest {
			strongest, c.night = h.weight, h.night
		}
		weighted += h.delta * float64(h.weight)
		weight += h.weight
		s.EnvironmentInputs = append(s.EnvironmentInputs, binding.Kind)
		s.EnvironmentIgnored--
	}
	if weight == 0 {
		return 0
	}
	s.Environment = s.EnvironmentInputs[0]
	if len(s.EnvironmentInputs) > 1 {
		s.Environment = "combined"
	}
	return weighted / float64(weight)
}
