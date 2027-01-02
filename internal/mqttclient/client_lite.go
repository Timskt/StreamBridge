//go:build lite || liteweb

package mqttclient

import (
	"context"
	"errors"

	"streambridge/internal/config"
)

type Client struct{}

func Start(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error) (*Client, error) {
	return StartWithActions(parent, c, update, nil, nil)
}

func (*Client) Close() {}

func (*Client) PublishWorkflow(WorkflowNotice) (string, error) { return "", ErrUnavailable }

func (*Client) WorkflowDeliveries() []Delivery { return nil }

func (*Client) AddInputDrops(*InputDrops) {}

func (*Client) ConnectionStatus() ConnectionStatus { return ConnectionStatus{} }

func StartWithRecording(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, trigger func(string) error) (*Client, error) {
	return StartWithActions(parent, c, update, trigger, nil)
}

func StartWithActions(_ context.Context, c config.MQTTConfig, _ func(string, string, []byte) error, _ func(string) error, _ func(source, filter, action, id, scene, mode string, ttlSeconds int) error) (*Client, error) {
	if !c.Disabled && (c.Broker != "" || c.SceneTriggers || c.HasWorkflowRoutes()) {
		return nil, errors.New("MQTT integrations require the standard edition")
	}
	return nil, nil
}

func StartWithWorkflow(ctx context.Context, c config.MQTTConfig, update func(string, string, []byte) error, record func(string) error, scene func(string, string, string, string, string, string, int) error, _ WorkflowHandler) (*Client, error) {
	return StartWithActions(ctx, c, update, record, scene)
}

func PrepareWithWorkflow(ctx context.Context, c config.MQTTConfig, update func(string, string, []byte) error, record func(string) error, scene func(string, string, string, string, string, string, int) error, handler WorkflowHandler) (func() *Client, error) {
	_, err := StartWithWorkflow(ctx, c, update, record, scene, handler)
	return nil, err
}
