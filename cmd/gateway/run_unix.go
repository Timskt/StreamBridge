//go:build !windows

package main

import "streambridge/internal/config"

func runGateway(cfg *config.Config) error {
	return runConsole(cfg)
}
