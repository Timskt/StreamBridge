//go:build !windows

package main

import (
	"streambridge/internal/app"
	"streambridge/internal/config"
)

func runGateway(cfg *config.Config, options app.Options) error {
	return runConsole(cfg, options)
}
