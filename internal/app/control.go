//go:build !lite && !liteweb

package app

import (
	"errors"
	"slices"
	"time"

	"streambridge/internal/composite"
	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/control/onvif"
	"streambridge/internal/filter"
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
	} else if slices.ContainsFunc(cfg.Sources, func(source config.Source) bool {
		return slices.ContainsFunc(source.VirtualChannels, func(channel config.VirtualChannel) bool { return channel.Filter == "" })
	}) {
		if err := filter.Check(config.Filter{ID: "virtual-channel"}); err != nil {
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
