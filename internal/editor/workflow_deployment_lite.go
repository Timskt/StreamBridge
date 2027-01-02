//go:build lite || liteweb

package editor

import (
	"errors"

	"streambridge/internal/config"
)

func ValidateWorkflowSetFile(_, name string) error {
	if name == "" {
		return nil
	}
	return errors.New("workflow_set_file requires the standard edition with run --web")
}

func (*Server) ConfigureWorkflowSet(name string, _ bool) error {
	return ValidateWorkflowSetFile("", name)
}

func ValidateWorkflowDeployment(_ string, cfg *config.Config) error {
	if !cfg.HasWorkflowDeployment() {
		return nil
	}
	return errors.New("workflow_set and workflow_set_file require the standard edition with run --web")
}

func (*Server) ConfigureWorkflowDeployment(cfg *config.Config, _ bool) error {
	return ValidateWorkflowDeployment("", cfg)
}

func (*Server) syncWorkflowDeployment() error { return nil }

func (*Server) workflowDeploymentPending(*config.WorkflowSet) bool { return false }
