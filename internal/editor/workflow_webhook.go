package editor

import (
	"streambridge/internal/config"
	"streambridge/internal/webhook"
)

type workflowWebhookCommand struct {
	Receiver string `json:"receiver"`
	Level    string `json:"level"`
}

func decodeWorkflowWebhook(data []byte) (workflowWebhookCommand, bool) {
	var command workflowWebhookCommand
	if !uniqueWorkflowFields(data, map[string]bool{"receiver": true, "level": true}) || decodeWorkflowPayload(data, &command) != nil {
		return command, false
	}
	return command, config.ValidWebhookID(command.Receiver) && webhook.ValidLevel(command.Level)
}
