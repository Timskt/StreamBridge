//go:build !lite

package app

import (
	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/control/onvif"
)

const Lite = false

func CheckFeatures(*config.Config) error { return nil }

func newController(cfg config.ONVIFConfig) (control.PTZ, error) { return onvif.New(cfg) }
