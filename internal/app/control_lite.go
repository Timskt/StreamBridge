//go:build lite

package app

import (
	"errors"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

const Lite = true

var errONVIF = errors.New("ONVIF requires the standard edition of StreamBridge")

func CheckFeatures(cfg *config.Config) error {
	for _, c := range cfg.Sources {
		if c.ONVIF.Endpoint != "" {
			return errONVIF
		}
	}
	return nil
}

func newController(config.ONVIFConfig) (control.PTZ, error) { return nil, errONVIF }
