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

// ConnectionStatus contains only transport counts, fixed state codes and
// Unix millisecond timestamps. No broker or message data is retained here.
type ConnectionStatus struct {
	State                string `json:"state"`
	PublishOnly          bool   `json:"publish_only,omitempty"`
	Attempts             uint64 `json:"attempts"`
	ConnectFailures      uint64 `json:"connect_failures"`
	Disconnects          uint64 `json:"disconnects"`
	Reconnects           uint64 `json:"reconnects"`
	SubscriptionFailures uint64 `json:"subscription_failures"`
	LastAttemptMS        int64  `json:"last_attempt_ms,omitempty"`
	LastConnectedMS      int64  `json:"last_connected_ms,omitempty"`
	LastDisconnectMS     int64  `json:"last_disconnect_ms,omitempty"`
	LastFailure          string `json:"last_failure,omitempty"`
	LastFailureMS        int64  `json:"last_failure_ms,omitempty"`
	LastRecoveredMS      int64  `json:"last_recovered_ms,omitempty"`
	RecoveryDurationMS   int64  `json:"recovery_duration_ms"`
	NextRetryMS          int64  `json:"next_retry_ms,omitempty"`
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
