//go:build lite || liteweb

package main

import (
	"errors"

	"streambridge/internal/config"
)

func validateWorkflowDeployment(_ string, cfg *config.Config) error {
	if !cfg.HasWorkflowDeployment() {
		return nil
	}
	return errors.New("workflow_set and workflow_set_file require the standard edition with run --web")
}
