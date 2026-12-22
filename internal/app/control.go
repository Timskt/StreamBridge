//go:build !lite && !liteweb

package app

import (
	"errors"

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
	for _, source := range cfg.Sources {
		if source.Composite != nil {
			if err := composite.Check(); err != nil {
				return err
			}
			break
		}
	}
	for _, spec := range cfg.Filters {
		if err := filter.Check(spec); err != nil {
			return err
		}
	}
	return nil
}

func newController(cfg config.ONVIFConfig) (control.PTZ, error) { return onvif.New(cfg) }
