//go:build !lite && !liteweb

package main

import (
	"streambridge/internal/config"
	"streambridge/internal/editor"
)

func validateWorkflowDeployment(path string, cfg *config.Config) error {
	return editor.ValidateWorkflowDeployment(path, cfg)
}
