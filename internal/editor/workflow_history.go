package editor

import (
	"errors"
	"time"
)

const workflowHistoryMaxTTL = 86400

func validWorkflowRecordID(id string) bool {
	if len(id) < 26 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

func validateWorkflowHistoryPolicy(graph workflowGraphDefinition) error {
	if graph.HistoryTTLSeconds < 0 || graph.HistoryTTLSeconds > workflowHistoryMaxTTL {
		return errors.New("跨重启记录保留时间须为 0 至 86400 秒")
	}
	if graph.PersistScheduleSamples && (graph.HistoryTTLSeconds == 0 || graph.ReplayTTLSeconds == 0 || graph.IntervalSeconds == 0 && graph.Schedule == nil) {
		return errors.New("跨重启定时样本需要固定周期或日历触发、隔离回放和跨重启记录")
	}
	return nil
}

func minWorkflowDeadline(expiresAt, at time.Time, seconds int) time.Time {
	if deadline := at.Add(time.Duration(seconds) * time.Second); deadline.Before(expiresAt) {
		return deadline
	}
	return expiresAt
}

func (s *Server) restrictWorkflowEvidenceLocked(state *workflowGraphState) {
	s.workflowInput.replay.restrict(state)
	s.restrictWorkflowHistoryLocked(state)
	s.syncWorkflowDeliveriesLocked()
}
