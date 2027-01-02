package webhook

import (
	"crypto/rand"
	"errors"

	"streambridge/internal/config"
)

var (
	ErrUnavailable = errors.New("webhook receiver unavailable")
	ErrQueueFull   = errors.New("webhook queue full")
)

// WorkflowNotice deliberately contains only the operator's fixed graph
// metadata. Never include the triggering event, its ID, or variable values.
type WorkflowNotice struct {
	Receiver string `json:"receiver"`
	Level    string `json:"level"`
	Graph    string `json:"graph"`
	Revision uint64 `json:"revision"`
	Node     string `json:"node"`
	Origin   string `json:"origin"`
	Receipt  string `json:"receipt"`
}

func ValidLevel(level string) bool {
	return level == "info" || level == "warning" || level == "critical"
}

func (n WorkflowNotice) valid() bool {
	switch n.Origin {
	case "manual", "http", "mqtt", "interval", "calendar", "calendar_interval", "alert":
	default:
		return false
	}
	return config.ValidWebhookID(n.Receiver) && ValidLevel(n.Level) && config.ValidWorkflowID(n.Graph) &&
		len(n.Node) <= 48 && config.ValidAccountID(n.Node) && len(n.Receipt) >= 26 && len(n.Receipt) <= 64 && config.ValidAccountID(n.Receipt)
}

// NotifyWorkflow returns a correlation ID only after a successful enqueue.
// The worker keeps the same ID for all HTTP attempts and disk replays.
func (c *Client) NotifyWorkflow(n WorkflowNotice) (string, error) {
	if c == nil || c.workflowReceiver == "" || c.workflowReceiver != n.Receiver {
		return "", ErrUnavailable
	}
	n.Receipt = rand.Text()
	if !n.valid() {
		return "", ErrUnavailable
	}
	if err := c.enqueue(notification{workflow: &n}); err != nil {
		return "", err
	}
	return n.Receipt, nil
}
