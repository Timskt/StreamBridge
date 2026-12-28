package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDigitalCruiseConfig(t *testing.T) {
	cfg := validConfig()
	source := &cfg.Sources[0]
	source.Targets[0].Filter = "main"
	source.VirtualChannels = []VirtualChannel{{ID: "detail", ChannelID: "view", Filter: "main", Width: 640, Height: 360}}
	cfg.Filters = []Filter{{ID: "main", DirectorScenes: []DirectorScene{
		{ID: "wide", Audio: "camera", Layers: []FilterLayer{{Type: "crop", Width: 640, Height: 360}}},
		{ID: "near", Audio: "camera", Layers: []FilterLayer{{Type: "crop", Width: 320, Height: 180}}},
		{ID: "off", Audio: "camera", Layers: []FilterLayer{{Type: "crop", Disabled: true, Width: 640, Height: 360}}},
	}}}
	base := DigitalCruise{Source: source.ID, Filter: "main", Presets: []string{"wide", "near"}, Enabled: true, IntervalSeconds: 5}
	virtual := base
	virtual.Source += "#detail"
	cfg.DigitalCruises = []DigitalCruise{base, virtual}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil || !reflect.DeepEqual(parsed.DigitalCruises, cfg.DigitalCruises) {
		t.Fatalf("round trip: %v", err)
	}
	for _, mutate := range []func(*DigitalCruise){
		func(c *DigitalCruise) { c.Presets = []string{"wide"} },
		func(c *DigitalCruise) { c.Presets = []string{"wide", "wide"} },
		func(c *DigitalCruise) { c.Presets = []string{"wide", "off"} },
		func(c *DigitalCruise) { c.IntervalSeconds = 4 },
		func(c *DigitalCruise) { c.IntervalSeconds = 3601 },
		func(c *DigitalCruise) { c.Source = "missing" },
		func(c *DigitalCruise) { c.Source = source.ID + "#missing" },
		func(c *DigitalCruise) { c.Filter = "unknown" },
	} {
		candidate := base
		mutate(&candidate)
		cfg.DigitalCruises = []DigitalCruise{candidate}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("accepted invalid cruise: %+v", candidate)
		}
	}
	cfg.DigitalCruises = []DigitalCruise{base, base}
	if err := cfg.Validate(); err == nil {
		t.Fatal("accepted duplicate route")
	}
	cfg.DigitalCruises = []DigitalCruise{base}
	source.RTSPOutputs = []RTSPOutput{{Path: "other", Filter: "main"}}
	if err := cfg.validateDigitalCruises(map[string]Filter{"main": cfg.Filters[0]}); err == nil {
		t.Fatal("accepted shared rendition")
	}
}
