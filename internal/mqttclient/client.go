//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"log/slog"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"streambridge/internal/config"
)

type Client struct {
	client mqtt.Client
	stop   context.CancelFunc
	done   chan struct{}
}

func Start(parent context.Context, c config.MQTTConfig, update func(filterID, filename string, data []byte) error) (*Client, error) {
	if c.Broker == "" {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(parent)
	options := mqtt.NewClientOptions().
		AddBroker(c.Broker).
		SetClientID(c.ClientID).
		SetCleanSession(true).
		SetConnectTimeout(5 * time.Second).
		SetKeepAlive(time.Duration(c.KeepAliveSeconds) * time.Second).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5 * time.Second)
	if c.Username != "" {
		options.SetUsername(c.Username).SetPassword(c.Password)
	}
	prefix := c.TopicPrefix
	if prefix == "" {
		prefix = "streambridge"
	}
	options.SetOnConnectHandler(func(client mqtt.Client) {
		token := client.Subscribe(prefix+"/+/+", 0, func(_ mqtt.Client, message mqtt.Message) {
			parts := strings.Split(message.Topic(), "/")
			prefixParts := strings.Count(prefix, "/") + 1
			if len(parts) != prefixParts+2 || strings.Join(parts[:prefixParts], "/") != prefix || len(message.Payload()) > 1024 {
				return
			}
			filterID, filename := parts[len(parts)-2], parts[len(parts)-1]
			if err := update(filterID, filename, message.Payload()); err != nil {
				slog.Warn("MQTT overlay update rejected", "filter", filterID)
			}
		})
		if !token.WaitTimeout(5*time.Second) || token.Error() != nil {
			slog.Warn("MQTT overlay subscription failed")
		}
	})
	options.SetConnectionLostHandler(func(mqtt.Client, error) { slog.Warn("MQTT overlay disconnected") })
	client := mqtt.NewClient(options)
	result := &Client{client: client, stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(result.done)
		<-ctx.Done()
		client.Disconnect(250)
	}()
	// ConnectRetry runs in the background so a broker outage never holds up
	// camera input, SIP registration, or editor startup.
	client.Connect()
	return result, nil
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	c.stop()
	<-c.done
}
