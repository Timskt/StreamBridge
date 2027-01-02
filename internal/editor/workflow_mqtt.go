package editor

import (
	"context"
	"slices"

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
		case "webhook", workflowSnapshotAction:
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

func (s *Server) mqttWorkflowInput(ctx context.Context, message mqttclient.WorkflowMessage) error {
	if err := ctx.Err(); err != nil {
		return err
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
		allowed = false
		for i := range s.accounts {
			account := &s.accounts[i]
			if account.ID == message.AccountID {
				allowed = account.Role == "integration" && slices.Contains(account.Workflows, message.GraphID) &&
					program.integration.permits(account)
				break
			}
		}
	}
	s.workflowMu.Unlock()
	if !allowed {
		return automation.ErrWorkflowNode
	}
	// Recheck this revision under the regular scheduler lock. A concurrent
	// editor save must not turn an approved plan into a different action.
	event := automation.WorkflowEvent{ID: message.ID, Origin: "mqtt", NodeID: "graph." + message.GraphID, Payload: message.Payload}
	if definition.PersistDeliveryReceipts && message.AccountID != "" {
		event.ReceiptScope = "integration:" + message.AccountID
	}
	result, err := s.triggerWorkflowGraph(ctx, event, message.GraphID, &revision)
	if err != nil {
		return err
	}
	if !result.Success && !result.Pending {
		return errWorkflowActionFailed
	}
	return nil
}
