//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"streambridge/internal/config"
)

type variableMessage struct {
	mqtt.Message
	topic               string
	body                []byte
	retained, duplicate bool
}

func (m variableMessage) Topic() string   { return m.topic }
func (m variableMessage) Payload() []byte { return m.body }
func (m variableMessage) Retained() bool  { return m.retained }
func (m variableMessage) Duplicate() bool { return m.duplicate }

func TestMQTTVariableRoutes(t *testing.T) {
	const path = "sensors/variable/meter/set"
	input := config.MQTTVariableInput{ID: "meter", Namespace: "business", Key: "temp", Type: "number", TTLSeconds: 60}
	cfg := config.MQTTConfig{Broker: "mqtt://broker.invalid", ClientID: "edge", WorkflowAccount: "writer", WorkflowIDs: []string{"meter"},
		VariableInputs: []config.MQTTVariableInput{input}, SceneTriggers: true, RecordingTriggers: true, PublishTriggers: true, GBPlaybackTriggers: true}
	topics := map[string]byte{}
	routes := newWorkflowRoutes(cfg, "sensors", topics)
	message := variableMessage{topic: path}
	graph := variableMessage{topic: "sensors/workflow/meter/trigger"}
	if len(topics) != 2 || routes.admit(variableMessage{topic: path, retained: true}) || routes.admit(variableMessage{topic: path, duplicate: true}) ||
		routes.admit(variableMessage{topic: path, body: make([]byte, maxWorkflowPayloadBytes+1)}) ||
		routes.admit(variableMessage{topic: "sensors/variable/else/set"}) || !routes.admit(message) || !routes.admit(graph) || routes.admit(message) {
		t.Fatal("direct inputs must share graph admission limits after retained, DUP and unknown topics are rejected")
	}
	var drops InputDrops
	(&Client{drops: routes.drops}).AddInputDrops(&drops)
	if drops != (InputDrops{RateLimited: 1, RetainedDUP: 2, Oversized: 1}) {
		t.Fatal("incorrect pre-admission metrics", drops)
	}
	route := routes.topics[path]
	if route.Variable == nil || *route.Variable != input || route.VariableScope == "" || route.AccountID != "writer" || route.GraphID != "" ||
		route.PublishTriggers || route.SceneTriggers || route.RecordingTriggers || route.GBPlaybackTriggers {
		t.Fatal("direct route received graph permissions or lost its destination")
	}
	if newWorkflowRoutes(cfg, "sensors", topics).topics[path].VariableScope != route.VariableScope {
		t.Fatal("reconnecting lost the deduplication scope")
	}
	for _, change := range []func(*config.MQTTConfig){
		func(c *config.MQTTConfig) { c.ClientID = "other" },
		func(c *config.MQTTConfig) { c.Broker = "mqtt://other.invalid" },
	} {
		other := cfg
		change(&other)
		if newWorkflowRoutes(other, "sensors", topics).topics[path].VariableScope == route.VariableScope {
			t.Fatal("independent feeds share deduplication")
		}
	}
	cfg.VariableInputs[0].Key = "changed"
	var delivered WorkflowMessage
	handler := func(_ context.Context, m WorkflowMessage) error { delivered = m; return nil }
	for _, bad := range []string{
		`{}`, `{"event_id":"a"}`, `{"event_id":"a","payload":{"value":2}}`, `{"event_id":"a","value":1,"value":2}`,
		`{"event_id":"a","value":0,"key":"other"}`, `{"event_id":"a","VALUE":1}`, `{"event_id":"a","event_id":"b","value":2}`,
		`{"event_id":"a","value":1,"ttl_seconds":3}`, `{"event_id":"a","value":1,"account_id":"admin"}`,
		`{"event_id":"a","value":1,"node_id":"graph.meter"}`, `{"event_id":"a","value":1}{}`,
		`{"event_id":"a","value":1}` + strings.Repeat(" ", maxWorkflowPayloadBytes),
	} {
		if err := dispatchWorkflow(t.Context(), handler, route, []byte(bad)); !errors.Is(err, errWorkflowMessage) || delivered.ID != "" {
			t.Fatal("malformed input reached the scheduler")
		}
	}
	for _, value := range []string{`null`, `9007199254740993`, `true`, `"中文"`, `[1]`, `{"key":"other","value":5}`} {
		data := []byte(`{"value":` + value + `,"event_id":"sample"}`)
		if err := dispatchWorkflow(t.Context(), handler, route, data); err != nil || delivered.ID != "sample" || *delivered.Variable != input || string(delivered.Payload) != value {
			t.Fatal("direct JSON payload or immutable destination changed", err)
		}
	}
}

func TestMQTTVariableTwoClientRates(t *testing.T) {
	cfg := config.MQTTConfig{WorkflowIDs: []string{"report"}, VariableInputs: []config.MQTTVariableInput{{ID: "room"}}}
	primary := newWorkflowRoutes(cfg, "a", map[string]byte{})
	secondary := newWorkflowRoutes(cfg, "b", map[string]byte{})
	start := time.Unix(1000, 0)
	for i := range 600 {
		at := start.Add(time.Duration(i) * time.Second)
		for _, client := range []*workflowRoutes{primary, secondary} {
			if !client.allow(at) || !client.allow(at.Add(500*time.Millisecond)) || client.allow(at.Add(999*time.Millisecond)) {
				t.Fatal("paired clients did not sustain independent two-per-second budgets", i)
			}
		}
	}
}

func TestMQTTWorkflowRouteLimitsAndEnvelopes(t *testing.T) {
	topics := map[string]byte{}
	if newWorkflowRoutes(config.MQTTConfig{}, "site", topics) != nil || len(topics) != 0 {
		t.Fatal("disabled MQTT workflows allocated routes")
	}
	cfg := config.MQTTConfig{WorkflowIDs: []string{"sensor", "status"}, SceneTriggers: true, WorkflowAccount: "relay"}
	routes := newWorkflowRoutes(cfg, "site", topics)
	if len(topics) != 2 || routes.topics["site/workflow/status/trigger"].GraphID != "status" {
		t.Fatal("incorrect workflow allowlist")
	}
	now := time.Now()
	if !routes.allow(now) || !routes.allow(now.Add(time.Millisecond)) || routes.allow(now.Add(999*time.Millisecond)) || !routes.allow(now.Add(time.Second)) || routes.allow(now.Add(time.Second)) {
		t.Fatal("default sliding rate is not two messages per second per client")
	}
	route := routes.topics["site/workflow/sensor/trigger"]
	count := 0
	trigger := func(_ context.Context, message WorkflowMessage) error {
		count++
		if message.AccountID != "relay" || message.GraphID != "sensor" || message.ID != "read-1" || !message.SceneTriggers || message.RecordingTriggers || string(message.Payload) != `{"value":9007199254740993}` {
			t.Fatal("unexpected MQTT workflow delivery")
		}
		return nil
	}
	valid := `{"event_id":"read-1","payload":{"value":9007199254740993}}`
	for _, invalid := range []string{
		`{"event_id":"x","payload":{},"account_id":"relay"}`,
		"", "null", "[]", "{}", valid + "{}", strings.Repeat(" ", maxWorkflowPayloadBytes-len(valid)+1) + valid,
		`{"event_id":"x","payload":null}`, `{"event_id":"x","payload":[]}`,
		`{"event_id":"../bad","payload":{}}`, `{"event_id":"x","event_id":"x","payload":{}}`,
		`{"event_id":"x","payload":{},"payload":{}}`, `{"event_id":"x","payload":{},"node_id":"graph.other"}`,
		`{"event_id":"x","payload":{},"scene_triggers":true}`, `{"EVENT_ID":"x","payload":{}}`,
	} {
		if err := dispatchWorkflow(t.Context(), trigger, route, []byte(invalid)); !errors.Is(err, errWorkflowMessage) {
			t.Fatal("invalid workflow envelope accepted")
		}
	}
	if err := dispatchWorkflow(t.Context(), trigger, route, []byte(valid)); err != nil || count != 1 {
		t.Fatal("valid message failed", err)
	}
}

func BenchmarkMQTTVariableEnvelope(b *testing.B) {
	route := WorkflowMessage{Variable: &config.MQTTVariableInput{ID: "room", Type: "number"}}
	data := []byte(`{"event_id":"sensor-2345","value":23.5}`)
	handler := func(context.Context, WorkflowMessage) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		if err := dispatchWorkflow(b.Context(), handler, route, data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMQTTWorkflowAdmission(b *testing.B) {
	routes := newWorkflowRoutes(config.MQTTConfig{WorkflowIDs: []string{"sensor"}}, "site", map[string]byte{})
	now := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		if !routes.allow(now) {
			b.Fatal("unexpected throttling")
		}
		now = now.Add(time.Second)
	}
}
