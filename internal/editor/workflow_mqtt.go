package editor

import (
	"context"
	"slices"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

const workflowMQTTPublishAction = "mqtt_publish"

func decodeWorkflowMQTTPublish(data []byte) (mqttclient.PublishCommand, bool) {
	var command mqttclient.PublishCommand
	valid := uniqueWorkflowFields(data, map[string]bool{"client": true, "destination": true, "level": true}) &&
		decodeWorkflowPayload(data, &command) == nil && command.Valid()
	return command, valid
}

// Only preconfigured action destinations may be reached by an MQTT sender.
// The graph can map an input field to a variable value, but its scope, key,
// type and TTL must be fixed by the editing operator. Check every branch
// before admission, so a denied action cannot leave partial side effects.
func (g *workflowGraphDefinition) permitsMQTT(message mqttclient.WorkflowMessage) bool {
	for _, node := range g.Nodes {
		if node.Hysteresis != nil {
			if message.AccountID == "" {
				return false
			}
			continue
		}
		if node.When != nil || node.IsScript() {
			continue
		}
		if len(node.Payload) == 0 {
			return false
		}
		switch node.Action {
		case "set_variable":
			if message.AccountID == "" {
				var target workflowVariableCommand
				if decodeWorkflowPayload(node.Payload, &target) != nil || !slices.Contains(config.VariableNamespaces(), defaultVariableNamespace(target.Namespace)) {
					return false
				}
			}
		case "recording_trigger":
			if !message.RecordingTriggers {
				return false
			}
		case "director_scene":
			if !message.SceneTriggers {
				return false
			}
		case "appearance":
			// Existing scene-only clients have no permission for rule actions.
			if !message.SceneTriggers || message.AccountID == "" {
				return false
			}
		case "webhook", workflowSnapshotAction, workflowCollectionAction:
			if message.AccountID == "" {
				return false
			}
		case workflowGBPlaybackAction:
			if message.AccountID == "" || !message.GBPlaybackTriggers {
				return false
			}
		case workflowMQTTPublishAction:
			if message.AccountID == "" || !message.PublishTriggers {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *Server) mqttIntegration(id string) *monitorAccount {
	for i := range s.accounts {
		account := &s.accounts[i]
		if account.ID == id && account.Role == "integration" {
			return account
		}
	}
	return nil
}

// The sender supplies only an event ID and one raw JSON value. Never decode
// value into an action command, even when it happens to be a JSON object.
func (s *Server) mqttVariableInput(ctx context.Context, message mqttclient.WorkflowMessage, account *monitorAccount, auditID uint64) error {
	input := message.Variable
	if message.GraphID != "" || message.AccountID == "" || account == nil || !s.availableScopes().Includes(input.Namespace) ||
		!slices.Contains(account.Write, input.Namespace+":"+input.Key) {
		return automation.ErrVariablePermission
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		return err
	}
	event := automation.WorkflowEvent{ID: message.ID, Origin: "mqtt", NodeID: "set_variable", Payload: message.Payload, AuditID: auditID}
	result, err := workflow.TriggerScoped(ctx, message.VariableScope, event, func(ctx context.Context, _ automation.WorkflowNode, event automation.WorkflowEvent) error {
		return s.setWorkflowVariable(ctx, workflowVariableCommand{
			Namespace: input.Namespace, Key: input.Key, Type: automation.VariableType(input.Type),
			Value: event.Payload, TTLSeconds: &input.TTLSeconds,
		})
	})
	if err != nil {
		return err
	}
	if !result.Success {
		return errWorkflowActionFailed
	}
	return nil
}

func (s *Server) mqttWorkflowInput(ctx context.Context, message mqttclient.WorkflowMessage) (err error) {
	if app.Lite {
		return automation.ErrWorkflowNode
	}
	account := s.mqttIntegration(message.AccountID)
	role := "unbound"
	if account != nil {
		role = account.Role
	} else if message.AccountID != "" {
		role = "unknown"
	}
	entry := s.newAuditRequest("mqtt", "trigger", role, account)
	if message.Variable != nil {
		entry.Operation = "variable_write"
	}
	var result automation.WorkflowExecution
	defer func() {
		entry.Decision = mqttAuditDecision(err, result.Pending)
		s.workflowAudit.add(entry)
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if message.Variable != nil {
		return s.mqttVariableInput(ctx, message, account, entry.Sequence)
	}
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	if err != nil {
		s.workflowMu.Unlock()
		return err
	}
	revision := state.Current.Revision
	definition := state.graphAt(message.GraphID, revision)
	program := state.programs[message.GraphID]
	allowed := definition != nil && program != nil
	if allowed {
		// Resolve once at publication. A shared step always requires account
		// grants, even if its current verb permits unbound local MQTT inputs.
		plan := *definition
		if program.boundNodes != nil {
			plan.Nodes = program.boundNodes
			allowed = message.AccountID != ""
		}
		allowed = allowed && plan.permitsMQTT(message)
	}
	if allowed && message.AccountID != "" {
		allowed = account != nil && slices.Contains(account.Workflows, message.GraphID) && program.integration.permits(account)
	}
	s.workflowMu.Unlock()
	if !allowed {
		return automation.ErrWorkflowNode
	}
	// Recheck this revision under the regular scheduler lock. A concurrent
	// editor save must not turn an approved plan into a different action.
	event := automation.WorkflowEvent{ID: message.ID, Origin: "mqtt", NodeID: "graph." + message.GraphID, Payload: message.Payload, AuditID: entry.Sequence}
	if definition.PersistDeliveryReceipts && message.AccountID != "" {
		event.ReceiptScope = "integration:" + message.AccountID
	}
	result, err = s.triggerWorkflowGraph(ctx, event, message.GraphID, &revision)
	if err != nil {
		return err
	}
	if !result.Success && !result.Pending {
		return errWorkflowActionFailed
	}
	return nil
}
