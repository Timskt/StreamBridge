//go:build lite || liteweb

package mqttclient

import (
	"context"
	"errors"

	"streambridge/internal/config"
)

type Client struct{}

func Start(_ context.Context, c config.MQTTConfig, _ func(string, string, []byte) error) (*Client, error) {
	if c.Broker != "" {
		return nil, errors.New("MQTT overlays require the standard edition")
	}
	return nil, nil
}

func (*Client) Close() {}

func StartWithRecording(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, _ func(string) error) (*Client, error) {
	return Start(parent, c, update)
}
