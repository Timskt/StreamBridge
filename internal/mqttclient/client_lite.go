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

func StartWithRecording(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, trigger func(string) error) (*Client, error) {
	return StartWithActions(parent, c, update, trigger, nil)
}

func StartWithActions(_ context.Context, c config.MQTTConfig, _ func(string, string, []byte) error, _ func(string) error, _ func(source, filter, action, id, scene, mode string, ttlSeconds int) error) (*Client, error) {
	if !c.Disabled && (c.Broker != "" || c.SceneTriggers || c.WorkflowAccount != "" || len(c.WorkflowIDs) > 0) {
		return nil, errors.New("MQTT integrations require the standard edition")
	}
	return nil, nil
}

func StartWithWorkflow(ctx context.Context, c config.MQTTConfig, update func(string, string, []byte) error, record func(string) error, scene func(string, string, string, string, string, string, int) error, _ WorkflowHandler) (*Client, error) {
	return StartWithActions(ctx, c, update, record, scene)
}
