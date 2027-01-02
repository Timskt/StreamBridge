//go:build lite || liteweb

package editor

import "streambridge/internal/automation"

type workflowDeliveryLog struct{}

func (*Server) syncWorkflowDeliveriesLocked() {}
func (*Server) stopWorkflowDeliveries()       {}
func (*Server) workflowDeliveryView() any     { return nil }
func (*Server) prepareWorkflowDeliveryLocked(*automation.WorkflowEvent, bool) error {
	return automation.ErrWorkflowNode
}
