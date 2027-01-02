package editor

import (
	"context"
	"errors"
	"time"

	"streambridge/internal/automation"
)

var errWorkflowHysteresis = errors.New("滞回状态变量更新失败，请检查布尔类型、配额和素材状态")

func (s *Server) applyWorkflowHysteresis(ctx context.Context, spec automation.WorkflowHysteresis, zone automation.WorkflowHysteresisZone) (bool, error) {
	store, err := s.variableStoreForEditor()
	if err != nil {
		return false, errWorkflowHysteresis
	}
	s.variableMutationMu.Lock()
	defer s.variableMutationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !s.availableScopes().Includes(spec.Namespace) {
		return false, errWorkflowHysteresis
	}
	ttl := time.Duration(spec.TTLSeconds) * time.Second
	value, previous, err := store.UpdateHysteresis(variableWorkflowState, spec.Namespace, spec.Key, zone, ttl)
	if err != nil {
		return false, errWorkflowHysteresis
	}
	if result := s.updateVariableOverlay(spec.Namespace, spec.Key, &value); result["error"] != nil {
		return previous, errWorkflowHysteresis
	}
	return previous, nil
}
