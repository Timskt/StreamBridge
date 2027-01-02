//go:build !lite && !liteweb

package mqttclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
	"unicode/utf8"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"streambridge/internal/config"
)

const maxWorkflowPayloadBytes = 16 << 10

type workflowRoutes struct {
	accountID           string
	topics              map[string]string
	recording, scenes   bool
	publish, gbPlayback bool
	mu                  sync.Mutex
	limit               int
	arrivals            []time.Time
	next                int
}

func newWorkflowRoutes(c config.MQTTConfig, prefix string, topics map[string]byte) *workflowRoutes {
	if len(c.WorkflowIDs) == 0 {
		return nil
	}
	limit := c.WorkflowRate
	if limit == 0 {
		limit = 2
	}
	routes := &workflowRoutes{
		accountID: c.WorkflowAccount,
		topics:    make(map[string]string, len(c.WorkflowIDs)),
		recording: c.RecordingTriggers, scenes: c.SceneTriggers,
		publish: c.PublishTriggers, gbPlayback: c.GBPlaybackTriggers,
		limit: limit, arrivals: make([]time.Time, limit),
	}
	for _, id := range c.WorkflowIDs {
		topic := prefix + "/workflow/" + id + "/trigger"
		topics[topic] = 0
		routes.topics[topic] = id
	}
	return routes
}

// Admit commands before they can fill the shared ordered queue. Keep the
// rolling one-second limit across reconnects and all graphs on this client.
func (r *workflowRoutes) admit(message mqtt.Message) bool {
	if _, matched := r.topics[message.Topic()]; !matched {
		// Preserve the tighter size limits on existing commands.
		return r.accountID == "" && len(message.Payload()) <= maxScenePayloadBytes
	}
	if message.Retained() || message.Duplicate() {
		return false
	}
	return r.allow(time.Now())
}

func (r *workflowRoutes) allow(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.arrivals[r.next]) < time.Second {
		return false
	}
	r.arrivals[r.next] = now
	r.next = (r.next + 1) % r.limit
	return true
}

var errWorkflowMessage = errors.New("invalid MQTT workflow message")

func (r *workflowRoutes) dispatch(ctx context.Context, handler WorkflowHandler, graphID string, data []byte) error {
	if len(data) > maxWorkflowPayloadBytes || !utf8.Valid(data) {
		return errWorkflowMessage
	}
	// Require exact, unique envelope keys. A publisher cannot select a node,
	// override permissions or supply the workflow revision.
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return errWorkflowMessage
	}
	var id string
	var payload json.RawMessage
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return errWorkflowMessage
		}
		switch key {
		case "event_id":
			if id != "" || d.Decode(&id) != nil || !sceneToken(id, 128) {
				return errWorkflowMessage
			}
		case "payload":
			if payload != nil || d.Decode(&payload) != nil || len(payload) == 0 || payload[0] != '{' {
				return errWorkflowMessage
			}
		default:
			return errWorkflowMessage
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') || d.Decode(new(any)) != io.EOF || id == "" || payload == nil {
		return errWorkflowMessage
	}
	return handler(ctx, WorkflowMessage{AccountID: r.accountID, GraphID: graphID, ID: id, Payload: payload,
		RecordingTriggers: r.recording, SceneTriggers: r.scenes, PublishTriggers: r.publish, GBPlaybackTriggers: r.gbPlayback})
}
