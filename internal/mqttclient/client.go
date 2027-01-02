//go:build !lite && !liteweb

package mqttclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"streambridge/internal/config"
	"streambridge/internal/overlaydata"
)

const maxScenePayloadBytes = 4 * 1024

type Client struct {
	stop      context.CancelFunc
	done      chan struct{}
	publisher *workflowPublisher
	drops     *inputDropCounters
}

func Start(parent context.Context, c config.MQTTConfig, update func(filterID, filename string, data []byte) error) (*Client, error) {
	return StartWithActions(parent, c, update, nil, nil)
}

// StartWithRecording preserves the two-level overlay topic, and only adds
// the distinct recording command topic when the configuration opts in.
func StartWithRecording(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, trigger func(string) error) (*Client, error) {
	return StartWithActions(parent, c, update, trigger, nil)
}

// StartWithActions starts the ordered overlay and opt-in command consumer.
func StartWithActions(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, recordingTrigger func(string) error, sceneTrigger func(source, filter, action, id, scene, mode string, ttlSeconds int) error) (*Client, error) {
	return StartWithWorkflow(parent, c, update, recordingTrigger, sceneTrigger, nil)
}

func StartWithWorkflow(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, recordingTrigger func(string) error, sceneTrigger func(source, filter, action, id, scene, mode string, ttlSeconds int) error, handler WorkflowHandler) (*Client, error) {
	start, err := PrepareWithWorkflow(parent, c, update, recordingTrigger, sceneTrigger, handler)
	if err != nil || start == nil {
		return nil, err
	}
	return start(), nil
}

// PrepareWithWorkflow checks the complete route set and handler contract.
// A disabled integration has no start function. No connection is made until
// the caller has committed the configuration.
func PrepareWithWorkflow(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, recordingTrigger func(string) error, sceneTrigger func(source, filter, action, id, scene, mode string, ttlSeconds int) error, handler WorkflowHandler) (func() *Client, error) {
	if c.Disabled {
		return nil, nil
	}
	if c.HasWorkflowRoutes() {
		if err := config.ValidateMQTT(c); err != nil {
			return nil, err
		}
		if c.HasWorkflowInputs() && handler == nil {
			return nil, errors.New("MQTT workflow handler unavailable")
		}
	}
	if c.Broker == "" {
		if c.SceneTriggers {
			return nil, errors.New("MQTT scene triggers require a broker")
		}
		return nil, nil
	}
	if update == nil && !c.PublishOnly {
		return nil, errors.New("MQTT overlay handler unavailable")
	}
	if c.RecordingTriggers && recordingTrigger == nil {
		return nil, errors.New("MQTT recording trigger unavailable")
	}
	if c.SceneTriggers && sceneTrigger == nil {
		return nil, errors.New("MQTT scene trigger unavailable")
	}
	return func() *Client {
		return startWorkflow(parent, c, update, recordingTrigger, sceneTrigger, handler)
	}, nil
}

func startWorkflow(parent context.Context, c config.MQTTConfig, update func(string, string, []byte) error, recordingTrigger func(string) error, sceneTrigger func(source, filter, action, id, scene, mode string, ttlSeconds int) error, handler WorkflowHandler) *Client {
	payloadLimit := overlaydata.MaxBytes
	if c.SceneTriggers {
		payloadLimit = maxScenePayloadBytes
	}
	if c.HasWorkflowInputs() {
		payloadLimit = maxWorkflowPayloadBytes
	}
	ctx, cancel := context.WithCancel(parent)
	options := mqtt.NewClientOptions().
		AddBroker(c.Broker).
		SetClientID(c.ClientID).
		SetCleanSession(true).
		SetConnectTimeout(5 * time.Second).
		SetMaxIncomingPacketSize(uint32(65535 + payloadLimit + 4)).
		SetWriteTimeout(5 * time.Second).
		SetKeepAlive(time.Duration(c.KeepAliveSeconds) * time.Second).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5 * time.Second)
	if c.Username != "" {
		options.SetUsername(c.Username).SetPassword(c.Password)
	}
	prefix := c.InputPrefix()
	// Account-bound clients subscribe only to explicit graph and variable
	// routes. Legacy direct commands have no per-destination grants.
	topics := make(map[string]byte)
	if c.WorkflowAccount == "" && !c.PublishOnly {
		topics[prefix+"/+/+"] = 0
	}
	workflows := newWorkflowRoutes(c, prefix, topics)
	if c.RecordingTriggers && c.WorkflowAccount == "" {
		topics[prefix+"/recording/+/trigger"] = 0
	} else {
		recordingTrigger = nil
	}
	if c.SceneTriggers && c.WorkflowAccount == "" {
		topics[prefix+"/scene/+/+/+"] = 0
	} else {
		sceneTrigger = nil
	}
	// Paho's ordered router must never wait for a disk sync or the gateway
	// reload lock. One bounded consumer preserves update order at QoS 0.
	var queue chan mqtt.Message
	if len(topics) > 0 {
		queue = make(chan mqtt.Message, 16)
		options.SetOnConnectHandler(func(client mqtt.Client) {
			if ctx.Err() != nil {
				return
			}
			token := client.SubscribeMultiple(topics, func(_ mqtt.Client, message mqtt.Message) {
				if ctx.Err() != nil || workflows == nil && len(message.Payload()) > payloadLimit {
					return
				}
				if workflows != nil && !workflows.admit(message) {
					return
				}
				select {
				case queue <- message:
				default:
					if workflows != nil {
						if _, matched := workflows.topics[message.Topic()]; matched {
							workflows.drops.queueFull.Add(1)
						}
					}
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
	}
	options.SetConnectionLostHandler(func(mqtt.Client, error) { slog.Warn("MQTT disconnected") })
	result := &Client{stop: cancel, done: make(chan struct{})}
	if workflows != nil {
		result.drops = workflows.drops
	}
	if len(c.WorkflowPublish) != 0 {
		result.publisher = newWorkflowPublisher(ctx, c, options)
	}
	client := mqtt.NewClient(options)
	if p := result.publisher; p != nil {
		p.client = client
	}
	// ConnectRetry runs in the background so a broker outage never holds up
	// camera input, SIP registration, or editor startup.
	client.Connect()
	go func() {
		defer close(result.done)
		defer client.Disconnect(250)
		if p := result.publisher; p != nil {
			if queue == nil {
				p.run()
				return
			}
			go p.run()
			defer func() { <-p.done }()
		}
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case message := <-queue:
				if workflows != nil {
					if route, ok := workflows.topics[message.Topic()]; ok {
						if err := dispatchWorkflow(ctx, handler, route, message.Payload()); err != nil && ctx.Err() == nil {
							if errors.Is(err, errWorkflowMessage) {
								workflows.drops.malformed.Add(1)
							}
							slog.Warn("MQTT workflow or variable input rejected")
						}
						continue
					}
				}
				dispatch(message, prefix, update, recordingTrigger, sceneTrigger)
			}
		}
	}()
	return result
}

func dispatch(message mqtt.Message, prefix string, update func(string, string, []byte) error, recordingTrigger func(string) error, sceneTrigger func(source, filter, action, id, scene, mode string, ttlSeconds int) error) {
	path, ok := strings.CutPrefix(message.Topic(), prefix+"/")
	if !ok {
		return
	}
	parts := strings.SplitN(path, "/", 5)
	if len(parts) == 2 {
		if len(message.Payload()) > overlaydata.MaxBytes {
			return
		}
		if err := update(parts[0], parts[1], message.Payload()); err != nil {
			slog.Warn("MQTT overlay update rejected")
		}
		return
	}
	if sceneTrigger != nil && len(parts) == 4 && parts[0] == "scene" {
		dispatchScene(message, parts[1], parts[2], parts[3], sceneTrigger)
		return
	}
	if recordingTrigger == nil || len(parts) != 3 || parts[0] != "recording" || parts[1] == "" || parts[2] != "trigger" {
		return
	}
	// A retained value is useful for a text layer, but replaying a past
	// command on reconnect would start an unrelated recording.
	if message.Retained() || message.Duplicate() || string(message.Payload()) != "1" {
		return
	}
	if err := recordingTrigger(parts[1]); err != nil {
		slog.Warn("MQTT recording trigger rejected")
	}
}

func dispatchScene(message mqtt.Message, source, filter, action string, trigger func(source, filter, action, id, scene, mode string, ttlSeconds int) error) {
	if message.Retained() || message.Duplicate() || len(message.Payload()) > maxScenePayloadBytes || !sceneToken(source, 96) || !sceneToken(filter, 96) {
		return
	}
	if action != "trigger" && action != "cancel" && action != "renew" {
		return
	}
	var command struct {
		ID         string `json:"id"`
		Scene      string `json:"scene"`
		Mode       string `json:"mode"`
		TTLSeconds int    `json:"ttl_seconds"`
	}
	decoder := json.NewDecoder(bytes.NewReader(message.Payload()))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF || !sceneToken(command.ID, 128) || command.TTLSeconds < 0 || command.TTLSeconds > 3600 {
		return
	}
	switch action {
	case "trigger":
		if !sceneToken(command.Scene, 128) {
			return
		}
		switch command.Mode {
		case "set":
			if command.TTLSeconds != 0 {
				return
			}
		case "insert", "overlay":
			if command.TTLSeconds == 0 {
				return
			}
		case "fault":
		default:
			return
		}
	case "cancel":
		if command.Scene != "" || command.Mode != "" || command.TTLSeconds != 0 {
			return
		}
	case "renew":
		if command.Scene != "" || command.Mode != "" || command.TTLSeconds == 0 {
			return
		}
	}
	if err := trigger(source, filter, action, command.ID, command.Scene, command.Mode, command.TTLSeconds); err != nil {
		slog.Warn("MQTT scene trigger rejected")
	}
}

func sceneToken(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit || value == "." || value == ".." {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	c.stop()
	<-c.done
}
