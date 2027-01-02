package config

import (
	"fmt"
	"iter"
	"slices"
)

// LiveInputs includes inactive items so that enabling a scheduled or disabled
// item never bypasses dependency and privacy checks.
func (v *VirtualSource) LiveInputs() iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		if v == nil {
			return
		}
		for _, item := range v.Playlist {
			if item.Source != "" && !yield(item.Source, item.Filter) {
				return
			}
		}
		if v.EndSource != "" {
			yield(v.EndSource, v.EndFilter)
		}
	}
}

func (c *Config) programInputs(used map[string]bool, filters map[string]Filter) (map[string]bool, error) {
	var byID map[string]*Source
	protected := make(map[string]bool)
	needsProtection := func(source *Source) bool {
		if value, known := protected[source.ID]; known {
			return value
		}
		value := source.programPrivacyEnabled(filters)
		protected[source.ID] = value
		return value
	}
	for i := range c.Sources {
		channel := &c.Sources[i]
		if channel.VirtualSource == nil {
			continue
		}
		for index, item := range channel.VirtualSource.Playlist {
			if item.Source == "" && item.Filter != "" {
				if _, err := item.ProgramFilter(filters[item.Filter]); err != nil {
					return nil, fmt.Errorf("source %q virtual_source.playlist[%d].filter: %w", channel.ID, index, err)
				}
			}
		}
		for sourceID, filterID := range channel.VirtualSource.LiveInputs() {
			if byID == nil {
				byID = make(map[string]*Source, len(c.Sources))
				for j := range c.Sources {
					source := &c.Sources[j]
					byID[source.ID] = source
				}
			}
			upstream := byID[sourceID]
			if upstream == nil || upstream.Disabled || upstream.VirtualSource != nil {
				return nil, fmt.Errorf("source %q virtual program input %q must reference an enabled network or composite source", channel.ID, sourceID)
			}
			spec, found := filters[filterID]
			if filterID != "" && !found {
				return nil, fmt.Errorf("source %q virtual program input %q references an unknown filter %q", channel.ID, sourceID, filterID)
			}
			if needsProtection(upstream) && !slices.ContainsFunc(spec.Layers, func(layer FilterLayer) bool {
				return layer.Appearance == nil && programPrivacyLayer(layer)
			}) {
				return nil, fmt.Errorf("source %q virtual program input %q requires a filter with permanent privacy protection", channel.ID, sourceID)
			}
			if upstream.Composite != nil {
				for tileIndex, tileID := range upstream.Composite.Sources {
					tileSource := byID[tileID]
					if tileSource == nil || tileSource.Disabled {
						return nil, fmt.Errorf("source %q virtual program input %q requires enabled composite tiles", channel.ID, sourceID)
					}
					if needsProtection(tileSource) && len(upstream.Composite.Tile(tileIndex).PrivacyMasks) == 0 {
						return nil, fmt.Errorf("source %q virtual program input %q requires privacy masks on composite tile %d", channel.ID, sourceID, tileIndex+1)
					}
				}
			}
			if c.FilterMaxWorkers > 0 && (upstream.Composite != nil && filterID != "" ||
				channel.hasFilteredOutput() && (upstream.Composite != nil || filterID != "")) {
				return nil, fmt.Errorf("source %q virtual program input %q cannot chain filter or composite workers when filter_max_workers is set", channel.ID, sourceID)
			}
			if used == nil {
				used = make(map[string]bool)
			}
			used[sourceID] = true
		}
	}
	return used, nil
}

func (s *Source) programPrivacyEnabled(filters map[string]Filter) bool {
	protected := func(id string) bool {
		return id != "" && slices.ContainsFunc(filters[id].AllLayers(), programPrivacyLayer)
	}
	return slices.ContainsFunc(s.Targets, func(o Platform) bool { return protected(o.Filter) }) ||
		slices.ContainsFunc(s.RTSPOutputs, func(o RTSPOutput) bool { return protected(o.Filter) }) ||
		slices.ContainsFunc(s.SRTOutputs, func(o SRTOutput) bool { return protected(o.Filter) }) ||
		slices.ContainsFunc(s.WHIPOutputs, func(o WHIPOutput) bool { return protected(o.Filter) }) ||
		slices.ContainsFunc(s.VirtualChannels, func(o VirtualChannel) bool { return protected(o.Filter) })
}

func programPrivacyLayer(layer FilterLayer) bool {
	return !layer.Disabled && (layer.Type == "mask" || layer.Type == "blur" || layer.Type == "mosaic")
}
