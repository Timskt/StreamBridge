package editor

import "streambridge/internal/automation"

// Keep collection actions separate from set_variable. That legacy action can
// take a whole event as its command and must never gain read access.
const workflowCollectionAction = "collect_variable"

type workflowCollectionCommand struct {
	workflowVariableCommand
	Operation     automation.VariableOperation `json:"operation,omitempty"`
	Capacity      *int                         `json:"capacity,omitempty"`
	WindowSeconds *int                         `json:"window_seconds,omitempty"`
}

func workflowVariableFields(action string, includeValue bool) map[string]bool {
	allowed := map[string]bool{"namespace": true, "key": true, "type": true, "ttl_seconds": true, "value": includeValue}
	if action == workflowCollectionAction {
		allowed["operation"], allowed["capacity"], allowed["window_seconds"] = true, true, true
	}
	return allowed
}

// Used for references and graph-wide authorization, including branches a
// particular event may never take. A value_path may supply the item only.
func workflowVariableDestination(node automation.GraphNode) (workflowVariableCommand, bool) {
	if node.Action == workflowCollectionAction {
		var command workflowCollectionCommand
		if !uniqueWorkflowFields(node.Payload, workflowVariableFields(node.Action, node.ValuePath == "")) || decodeWorkflowPayload(node.Payload, &command) != nil {
			return workflowVariableCommand{}, false
		}
		return command.workflowVariableCommand, true
	}
	var command workflowVariableCommand
	err := decodeWorkflowPayload(node.Payload, &command)
	return command, err == nil
}

func workflowCollectionMutation(payload []byte) (automation.VariableMutation, error) {
	var command workflowCollectionCommand
	if !uniqueWorkflowFields(payload, workflowVariableFields(workflowCollectionAction, true)) || decodeWorkflowPayload(payload, &command) != nil ||
		!command.Operation.IsCollection() || command.Operation == automation.VariableQueuePop || command.Value == nil || command.Type == "" {
		return automation.VariableMutation{}, errWorkflowPayload
	}
	ttl, err := variableTTL(command.TTLSeconds)
	if err != nil {
		return automation.VariableMutation{}, err
	}
	mutation := automation.VariableMutation{
		Principal: variableWorkflowState, Operation: command.Operation, TTL: ttl,
		Namespace: defaultVariableNamespace(command.Namespace), Key: command.Key,
		Value: automation.VariableValue{Type: command.Type, JSON: command.Value},
	}
	if !collectionLimits(&mutation, command.Capacity, command.WindowSeconds) {
		return automation.VariableMutation{}, errWorkflowPayload
	}
	return mutation, nil
}
