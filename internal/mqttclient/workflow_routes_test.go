//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestMQTTWorkflowRouteLimitsAndEnvelopes(t *testing.T) {
	topics := map[string]byte{}
	if newWorkflowRoutes(config.MQTTConfig{}, "site", topics) != nil || len(topics) != 0 {
		t.Fatal("disabled MQTT workflows allocated routes")
	}
	cfg := config.MQTTConfig{WorkflowIDs: []string{"sensor", "status"}, SceneTriggers: true, WorkflowAccount: "relay"}
	routes := newWorkflowRoutes(cfg, "site", topics)
	if len(topics) != 2 || routes.topics["site/workflow/status/trigger"] != "status" {
		t.Fatal("incorrect workflow allowlist")
	}
	now := time.Now()
	if !routes.allow(now) || !routes.allow(now.Add(time.Millisecond)) || routes.allow(now.Add(999*time.Millisecond)) || !routes.allow(now.Add(time.Second)) || routes.allow(now.Add(time.Second)) {
		t.Fatal("default sliding rate is not two messages per second per client")
	}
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
		if err := routes.dispatch(t.Context(), trigger, "sensor", []byte(invalid)); !errors.Is(err, errWorkflowMessage) {
			t.Fatal("invalid workflow envelope accepted")
		}
	}
	if err := routes.dispatch(t.Context(), trigger, "sensor", []byte(valid)); err != nil || count != 1 {
		t.Fatal("valid message failed", err)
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
