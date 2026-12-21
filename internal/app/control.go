//go:build !lite && !liteweb

package app

import (
	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/control/onvif"
	"streambridge/internal/filter"
)

const Lite = false
const LiteWeb = false
const Edition = "standard"

func CheckFeatures(cfg *config.Config) error {
	for _, spec := range cfg.Filters {
		if err := filter.Check(spec); err != nil {
			return err
		}
	}
	return nil
}

func newController(cfg config.ONVIFConfig) (control.PTZ, error) { return onvif.New(cfg) }
