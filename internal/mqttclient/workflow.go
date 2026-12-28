package mqttclient

import "context"

// The route and permissions always come from local configuration. Only ID and
// Payload are supplied by the remote sender.
type WorkflowMessage struct {
	AccountID         string
	GraphID           string
	ID                string
	Payload           []byte
	RecordingTriggers bool
	SceneTriggers     bool
}

type WorkflowHandler func(context.Context, WorkflowMessage) error
