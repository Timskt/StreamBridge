//go:build lite && !liteweb

package app

import (
	"errors"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

const Lite = true
const LiteWeb = false
const Edition = "lite"

var errONVIF = errors.New("ONVIF requires the standard edition of StreamBridge")

func CheckFeatures(cfg *config.Config) error {
	if cfg.MQTT.Broker != "" {
		return errors.New("MQTT overlays require the standard edition of StreamBridge")
	}
	if len(cfg.Filters) > 0 {
		return errors.New("video filters require the standard edition of StreamBridge")
	}
	for _, c := range cfg.Sources {
		if c.ONVIF.Endpoint != "" {
			return errONVIF
		}
	}
	return nil
}

func newController(config.ONVIFConfig) (control.PTZ, error) { return nil, errONVIF }
