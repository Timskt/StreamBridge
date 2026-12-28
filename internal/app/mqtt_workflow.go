package app

import (
	"context"
	"errors"
	"sync"

	"streambridge/internal/mqttclient"
)

// MQTT connects before the workbench starts. Its bounded consumer can wait for
// registration here without holding the gateway lock or the Paho network loop.
type mqttWorkflowInput struct {
	ready      chan struct{}
	generation uint64
	mu         sync.RWMutex
	handler    mqttclient.WorkflowHandler
}

// BindMQTTWorkflow attaches the workbench's existing scheduler and variable
// store. The returned cleanup stops new calls and drains admitted executions
// before the workbench tears down the scheduler.
func (g *Gateway) BindMQTTWorkflow(handler mqttclient.WorkflowHandler) func() {
	input := g.mqttWorkflow
	if input == nil {
		return func() {}
	}
	input.mu.Lock()
	input.handler = handler
	input.generation++
	generation := input.generation
	if generation == 1 {
		close(input.ready)
	}
	input.mu.Unlock()
	return func() {
		input.mu.Lock()
		// Cleanup from an older server must not detach its replacement.
		if input.generation == generation {
			input.handler = nil
		}
		input.mu.Unlock()
	}
}

var errMQTTWorkflowUnavailable = errors.New("MQTT workflow handler unavailable")

func (input *mqttWorkflowInput) trigger(ctx context.Context, event mqttclient.WorkflowMessage) error {
	if input == nil {
		return errMQTTWorkflowUnavailable
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-input.ready:
	}
	input.mu.RLock()
	defer input.mu.RUnlock()
	if input.handler == nil || ctx.Err() != nil {
		return errMQTTWorkflowUnavailable
	}
	return input.handler(ctx, event)
}
