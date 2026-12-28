package config

import (
	"errors"
	"fmt"
	"slices"
)

// DigitalCruise targets a single rendition. For a virtual channel Source is
// source#channel and Filter is the configured template, not the generated ID.
type DigitalCruise struct {
	Source          string   `yaml:"source" json:"source"`
	Filter          string   `yaml:"filter" json:"filter"`
	Presets         []string `yaml:"presets" json:"presets"`
	IntervalSeconds int      `yaml:"interval_seconds" json:"interval_seconds"`
	Enabled         bool     `yaml:"enabled" json:"enabled"`
}

func (c *Config) validateDigitalCruises(filters map[string]Filter) error {
	if len(c.DigitalCruises) == 0 {
		return nil
	}
	if len(c.DigitalCruises) > 128 {
		return errors.New("digital_cruises supports up to 128 routes")
	}
	type branch struct{ source, filter string }
	bindings := make(map[branch]int)
	for _, source := range c.Sources {
		for _, target := range source.Targets {
			bindings[branch{source.ID, target.Filter}]++
		}
		for _, target := range source.RTSPOutputs {
			bindings[branch{source.ID, target.Filter}]++
		}
		for _, target := range source.SRTOutputs {
			bindings[branch{source.ID, target.Filter}]++
		}
		for _, target := range source.WHIPOutputs {
			bindings[branch{source.ID, target.Filter}]++
		}
		for _, channel := range source.VirtualChannels {
			bindings[branch{source.ID + "#" + channel.ID, channel.Filter}]++
		}
	}
	for i, cruise := range c.DigitalCruises {
		key := branch{cruise.Source, cruise.Filter}
		filter, ok := filters[cruise.Filter]
		if !ok || bindings[key] != 1 {
			return fmt.Errorf("digital_cruises[%d] requires one uniquely bound output or virtual channel and at most one cruise per branch", i)
		}
		delete(bindings, key)
		if cruise.IntervalSeconds < 5 || cruise.IntervalSeconds > 3600 || len(cruise.Presets) < 2 || len(cruise.Presets) > 16 {
			return fmt.Errorf("digital_cruises[%d] requires 2-16 presets and interval_seconds 5-3600", i)
		}
		for j, id := range cruise.Presets {
			valid := slices.ContainsFunc(filter.DirectorScenes, func(scene DirectorScene) bool {
				return scene.ID == id && slices.ContainsFunc(scene.Layers, func(layer FilterLayer) bool {
					return layer.Type == "crop" && !layer.Disabled
				})
			})
			if !valid || slices.Contains(cruise.Presets[:j], id) {
				return fmt.Errorf("digital_cruises[%d].presets[%d] requires a unique scene with an enabled crop", i, j)
			}
		}
	}
	return nil
}
