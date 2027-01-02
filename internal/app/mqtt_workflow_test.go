package app

import (
	"context"
	"errors"
	"testing"

	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

func TestMQTTVariableEdition(t *testing.T) {
	client := config.MQTTConfig{ClientID: "edge", Broker: "tcp://127.0.0.1:1", WorkflowAccount: "writer",
		VariableInputs: []config.MQTTVariableInput{{ID: "x", Namespace: "web", Key: "x", Type: "bool", TTLSeconds: 1}}}
	cfg := &config.Config{MQTTClients: []config.MQTTConfig{client}}
	if !cfg.HasMQTTWorkflows() || (CheckFeatures(cfg) != nil) != Lite {
		t.Fatal("edition feature check ignored a direct-only input")
	}
	update := func(string, string, []byte) error { return nil }
	trigger := func(context.Context, mqttclient.WorkflowMessage) error { return nil }
	if start, err := mqttclient.PrepareWithWorkflow(t.Context(), client, update, nil, nil, nil); err == nil || start != nil {
		t.Fatal("direct input started without a handler")
	}
	start, err := mqttclient.PrepareWithWorkflow(t.Context(), client, update, nil, nil, trigger)
	if (err != nil) != Lite || (start == nil) != Lite {
		t.Fatal("unexpected direct input availability", err)
	}
	client.Disabled = true
	if start, err := mqttclient.PrepareWithWorkflow(t.Context(), client, update, nil, nil, trigger); err != nil || start != nil {
		t.Fatal("paused direct input allocated a client")
	}
}

func TestMQTTWorkflowRebind(t *testing.T) {
	input := &mqttWorkflowInput{ready: make(chan struct{})}
	gateway := &Gateway{mqttWorkflow: input}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := input.trigger(ctx, mqttclient.WorkflowMessage{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled startup returned %v", err)
	}
	first := gateway.BindMQTTWorkflow(func(context.Context, mqttclient.WorkflowMessage) error { return errors.New("stale handler") })
	second := gateway.BindMQTTWorkflow(func(context.Context, mqttclient.WorkflowMessage) error { return nil })
	first()
	if err := input.trigger(t.Context(), mqttclient.WorkflowMessage{}); err != nil {
		t.Fatalf("replacement handler lost: %v", err)
	}
	second()
	second()
	if err := input.trigger(t.Context(), mqttclient.WorkflowMessage{}); !errors.Is(err, errMQTTWorkflowUnavailable) {
		t.Fatalf("detached handler returned %v", err)
	}
}
