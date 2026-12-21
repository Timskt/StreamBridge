//go:build liteweb && !lite

package app

import (
	"errors"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

const Lite = true
const LiteWeb = true
const Edition = "lite-web"

var errUnsupported = errors.New("video filters, MQTT overlays and ONVIF require the standard edition")

func CheckFeatures(cfg *config.Config) error {
	if cfg.MQTT.Broker != "" || len(cfg.Filters) > 0 {
		return errUnsupported
	}
	for _, c := range cfg.Sources {
		if c.ONVIF.Endpoint != "" {
			return errUnsupported
		}
	}
	return nil
}

func newController(config.ONVIFConfig) (control.PTZ, error) { return nil, errUnsupported }
