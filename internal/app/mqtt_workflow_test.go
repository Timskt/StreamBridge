package app

import (
	"context"
	"errors"
	"testing"

	"streambridge/internal/mqttclient"
)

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
