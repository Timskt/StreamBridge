//go:build !lite && !liteweb

package mqttclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"streambridge/internal/config"
)

const maxWorkflowPayloadBytes = 16 << 10

type workflowRoutes struct {
	accountID string
	topics    map[string]WorkflowMessage
	drops     *inputDropCounters
	mu        sync.Mutex
	limit     int
	arrivals  []time.Time
	next      int
}

type inputDropCounters struct {
	rateLimited atomic.Uint64
	retainedDUP atomic.Uint64
	oversized   atomic.Uint64
	queueFull   atomic.Uint64
	malformed   atomic.Uint64
}

func (c *Client) AddInputDrops(total *InputDrops) {
	if c == nil || c.drops == nil {
		return
	}
	total.RateLimited += c.drops.rateLimited.Load()
	total.RetainedDUP += c.drops.retainedDUP.Load()
	total.Oversized += c.drops.oversized.Load()
	total.QueueFull += c.drops.queueFull.Load()
	total.Malformed += c.drops.malformed.Load()
}

func newWorkflowRoutes(c config.MQTTConfig, prefix string, topics map[string]byte) *workflowRoutes {
	if !c.HasWorkflowInputs() {
		return nil
	}
	limit := c.WorkflowRate
	if limit == 0 {
		limit = 2
	}
	routes := &workflowRoutes{
		accountID: c.WorkflowAccount,
		drops:     &inputDropCounters{},
		topics:    make(map[string]WorkflowMessage, len(c.WorkflowIDs)+len(c.VariableInputs)),
		limit:     limit, arrivals: make([]time.Time, limit),
	}
	for _, id := range c.WorkflowIDs {
		topic := prefix + "/workflow/" + id + "/trigger"
		topics[topic] = 0
		routes.topics[topic] = WorkflowMessage{
			AccountID: c.WorkflowAccount, GraphID: id,
			RecordingTriggers: c.RecordingTriggers, SceneTriggers: c.SceneTriggers,
			PublishTriggers: c.PublishTriggers, GBPlaybackTriggers: c.GBPlaybackTriggers,
		}
	}
	for _, input := range c.VariableInputs {
		topic := prefix + "/variable/" + input.ID + "/set"
		topics[topic] = 0
		// Keep the configured route stable across reconnects, without retaining
		// broker addresses in scheduler keys or exposing them in history.
		scope := sha256.Sum256([]byte(c.Broker + "\x00" + c.ClientID + "\x00" + topic))
		routes.topics[topic] = WorkflowMessage{
			AccountID: c.WorkflowAccount, Variable: &input, VariableScope: string(scope[:]),
		}
	}
	return routes
}

// Admit commands before they can fill the shared ordered queue. Keep the
// rolling one-second limit across reconnects, graphs and direct writes.
func (r *workflowRoutes) admit(message mqtt.Message) bool {
	if _, matched := r.topics[message.Topic()]; !matched {
		// Preserve the tighter size limits on existing commands.
		return r.accountID == "" && len(message.Payload()) <= maxScenePayloadBytes
	}
	if len(message.Payload()) > maxWorkflowPayloadBytes {
		r.drops.oversized.Add(1)
		return false
	}
	if message.Retained() || message.Duplicate() {
		r.drops.retainedDUP.Add(1)
		return false
	}
	if !r.allow(time.Now()) {
		r.drops.rateLimited.Add(1)
		return false
	}
	return true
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

func dispatchWorkflow(ctx context.Context, handler WorkflowHandler, route WorkflowMessage, data []byte) error {
	if len(data) > maxWorkflowPayloadBytes || !utf8.Valid(data) {
		return errWorkflowMessage
	}
	// Require exact, unique envelope keys. A publisher cannot select a node,
	// override permissions or supply the workflow revision.
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return errWorkflowMessage
	}
	field := "payload"
	if route.Variable != nil {
		field = "value"
	}
	var payload json.RawMessage
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return errWorkflowMessage
		}
		switch key {
		case "event_id":
			if route.ID != "" || d.Decode(&route.ID) != nil || !sceneToken(route.ID, 128) {
				return errWorkflowMessage
			}
		case field:
			if payload != nil || d.Decode(&payload) != nil || len(payload) == 0 || route.Variable == nil && payload[0] != '{' {
				return errWorkflowMessage
			}
		default:
			return errWorkflowMessage
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') || d.Decode(new(any)) != io.EOF || route.ID == "" || payload == nil {
		return errWorkflowMessage
	}
	route.Payload = payload
	return handler(ctx, route)
}
