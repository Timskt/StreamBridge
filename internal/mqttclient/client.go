//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"streambridge/internal/config"
	"streambridge/internal/overlaydata"
)

type Client struct {
	stop context.CancelFunc
	done chan struct{}
}

func Start(parent context.Context, c config.MQTTConfig, update func(filterID, filename string, data []byte) error) (*Client, error) {
	return StartWithRecording(parent, c, update, nil)
}

// StartWithRecording preserves the two-level overlay topic, and only adds
// the distinct recording command topic when the configuration opts in.
func StartWithRecording(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, trigger func(string) error) (*Client, error) {
	if c.Broker == "" {
		return nil, nil
	}
	if update == nil {
		return nil, errors.New("MQTT overlay handler unavailable")
	}
	if c.RecordingTriggers && trigger == nil {
		return nil, errors.New("MQTT recording trigger unavailable")
	}
	ctx, cancel := context.WithCancel(parent)
	options := mqtt.NewClientOptions().
		AddBroker(c.Broker).
		SetClientID(c.ClientID).
		SetCleanSession(true).
		SetConnectTimeout(5 * time.Second).
		SetMaxIncomingPacketSize(65535 + overlaydata.MaxBytes + 4).
		SetWriteTimeout(5 * time.Second).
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
	topics := map[string]byte{prefix + "/+/+": 0}
	if c.RecordingTriggers {
		topics[prefix+"/recording/+/trigger"] = 0
	} else {
		trigger = nil
	}
	// Paho's ordered router must never wait for a disk sync or the gateway
	// reload lock. One bounded consumer preserves update order at QoS 0.
	queue := make(chan mqtt.Message, 16)
	options.SetOnConnectHandler(func(client mqtt.Client) {
		if ctx.Err() != nil {
			return
		}
		token := client.SubscribeMultiple(topics, func(_ mqtt.Client, message mqtt.Message) {
			if len(message.Payload()) > overlaydata.MaxBytes || ctx.Err() != nil {
				return
			}
			select {
			case queue <- message:
			default:
				slog.Warn("MQTT command queue full")
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
			slog.Warn("MQTT subscription timed out")
		case <-token.Done():
			if token.Error() != nil {
				slog.Warn("MQTT subscription failed")
			} else if sub, ok := token.(*mqtt.SubscribeToken); ok {
				for _, code := range sub.Result() {
					if code == 0x80 {
						slog.Warn("MQTT subscription rejected by broker")
					}
				}
			}
		}
	})
	options.SetConnectionLostHandler(func(mqtt.Client, error) { slog.Warn("MQTT disconnected") })
	client := mqtt.NewClient(options)
	result := &Client{stop: cancel, done: make(chan struct{})}
	// ConnectRetry runs in the background so a broker outage never holds up
	// camera input, SIP registration, or editor startup.
	client.Connect()
	go func() {
		defer close(result.done)
		defer client.Disconnect(250)
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case message := <-queue:
				dispatch(message, prefix, update, trigger)
			}
		}
	}()
	return result, nil
}

func dispatch(message mqtt.Message, prefix string, update func(string, string, []byte) error, trigger func(string) error) {
	path, ok := strings.CutPrefix(message.Topic(), prefix+"/")
	if !ok {
		return
	}
	parts := strings.SplitN(path, "/", 4)
	if len(parts) == 2 {
		if err := update(parts[0], parts[1], message.Payload()); err != nil {
			slog.Warn("MQTT overlay update rejected")
		}
		return
	}
	if trigger == nil || len(parts) != 3 || parts[0] != "recording" || parts[1] == "" || parts[2] != "trigger" {
		return
	}
	// A retained value is useful for a text layer, but replaying a past
	// command on reconnect would start an unrelated recording.
	if message.Retained() || message.Duplicate() || string(message.Payload()) != "1" {
		return
	}
	if err := trigger(parts[1]); err != nil {
		slog.Warn("MQTT recording trigger rejected")
	}
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	c.stop()
	<-c.done
}
