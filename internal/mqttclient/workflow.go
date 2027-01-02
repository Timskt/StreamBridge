package mqttclient

import (
	"context"
	"errors"

	"streambridge/internal/config"
)

// The route and permissions always come from local configuration. Only ID and
// Payload are supplied by the remote sender.
type WorkflowMessage struct {
	AccountID          string
	GraphID            string
	Variable           *config.MQTTVariableInput
	VariableScope      string
	ID                 string
	Payload            []byte
	RecordingTriggers  bool
	SceneTriggers      bool
	PublishTriggers    bool
	GBPlaybackTriggers bool
}

type WorkflowHandler func(context.Context, WorkflowMessage) error

// InputDrops counts discarded graph and variable packets before workflow
// admission. All fields are cumulative since the MQTT clients started.
type InputDrops struct {
	RateLimited uint64 `json:"rate_limited,omitempty"`
	RetainedDUP uint64 `json:"retained_or_dup,omitempty"`
	Oversized   uint64 `json:"oversized,omitempty"`
	QueueFull   uint64 `json:"queue_full,omitempty"`
	Malformed   uint64 `json:"malformed,omitempty"`
}

var (
	ErrUnavailable = errors.New("MQTT workflow publisher unavailable")
	ErrQueueFull   = errors.New("MQTT workflow publish queue full")
)

type PublishCommand struct {
	Client      string `json:"client"`
	Destination string `json:"destination"`
	Level       string `json:"level"`
}

func (c PublishCommand) Valid() bool {
	return config.ValidAccountID(c.Client) && config.ValidWorkflowID(c.Destination) &&
		(c.Level == "info" || c.Level == "warning" || c.Level == "critical")
}

// WorkflowNotice contains only fixed workflow metadata. Event IDs, payloads,
// broker addresses and credentials never enter the outgoing envelope.
type WorkflowNotice struct {
	PublishCommand
	Graph    string `json:"graph"`
	Revision uint64 `json:"revision"`
	Node     string `json:"node"`
	Origin   string `json:"origin"`
	Receipt  string `json:"receipt"`
}

type Delivery struct {
	Receipt    string `json:"receipt"`
	Outcome    string `json:"outcome"`
	FinishedMS int64  `json:"finished_ms,omitempty"`
	ElapsedMS  int64  `json:"elapsed_ms,omitempty"`
}
