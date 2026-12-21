//go:build lite && !liteweb

package main

import (
	"errors"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func runWeb(string, int, string, *config.Config, app.Options) error {
	return errors.New("the Web console requires the standard edition of StreamBridge")
}
