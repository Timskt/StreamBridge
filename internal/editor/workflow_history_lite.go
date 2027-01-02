//go:build lite || liteweb

package editor

import "streambridge/internal/automation"

type workflowHistoryStore struct{}

func (*Server) startWorkflowHistoryLocked() {}

func (*Server) stopWorkflowHistory() {}

func (*Server) restrictWorkflowHistoryLocked(*workflowGraphState) {}

func (*Server) retainWorkflowExecution(workflowGraphDefinition, workflowGraphDefinition, string, workflowReplaySample, []automation.WorkflowGraphTrace, bool) {
}

func (*Server) workflowHistoryView() (string, any) { return "", nil }

func (*Server) workflowHistoryReplayLocked(string, string, uint64) (workflowReplaySample, bool) {
	return workflowReplaySample{}, false
}
