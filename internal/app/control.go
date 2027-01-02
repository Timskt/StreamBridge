//go:build !lite && !liteweb

package app

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"streambridge/internal/composite"
	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/control/onvif"
	"streambridge/internal/filter"
	"streambridge/internal/virtualsource"
)

const Lite = false
const LiteWeb = false
const Edition = "standard"

func CheckFeatures(cfg *config.Config) error {
	if cfg.FilterCPULimitPercent > 0 && !filter.CPUSupported() {
		return errors.New("filter_cpu_limit_percent requires Linux or Windows")
	}
	if slices.ContainsFunc(cfg.Sources, func(source config.Source) bool { return source.Composite != nil }) {
		if err := composite.Check(); err != nil {
			return err
		}
	}
	var needsH264, needsHEVC, needsRemux bool
	var templates map[string]config.Filter
	for _, source := range cfg.Sources {
		if spec := source.VirtualSource; spec != nil {
			for index, item := range spec.Playlist {
				if item.Source != "" || item.Filter == "" {
					continue
				}
				if templates == nil {
					templates = make(map[string]config.Filter, len(cfg.Filters))
					for _, template := range cfg.Filters {
						templates[template.ID] = template
					}
				}
				layers, err := item.ProgramFilter(templates[item.Filter])
				if err == nil {
					err = filter.CheckProgramLayers(layers, spec.WithDefaults())
				}
				if err != nil {
					return fmt.Errorf("source %q program %d: %w", source.ID, index+1, err)
				}
			}
			switch {
			case spec.VideoMode == "copy":
				needsRemux = true
			case spec.VideoCodec == "h265":
				needsHEVC = true
			default:
				needsH264 = true
			}
		}
		if slices.ContainsFunc(source.VirtualChannels, func(channel config.VirtualChannel) bool { return channel.Filter == "" }) {
			needsH264 = true
		}
	}
	if needsHEVC {
		if err := virtualsource.CheckHEVC(); err != nil {
			return err
		}
	}
	if needsH264 {
		if err := filter.Check(config.Filter{ID: "virtual-channel"}); err != nil {
			return err
		}
	} else if needsRemux && !needsHEVC {
		if _, err := filter.Executable(); err != nil {
			return err
		}
	}
	for _, spec := range cfg.Filters {
		if err := filter.Check(spec); err != nil {
			return err
		}
	}
	return nil
}

func newController(cfg config.ONVIFConfig) (control.PTZ, error) {
	controller, err := onvif.New(cfg)
	if err != nil {
		return nil, err
	}
	if !cfg.WebControl {
		return controller, nil
	}
	return control.NewWebPTZ(controller, time.Duration(cfg.WatchdogSecs)*time.Second), nil
}
