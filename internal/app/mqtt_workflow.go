package app

import (
	"context"
	"errors"
	"sync"

	"streambridge/internal/config"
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

func (g *Gateway) PublishWorkflow(notice mqttclient.WorkflowNotice) (string, error) {
	if g == nil || Lite {
		return "", mqttclient.ErrUnavailable
	}
	g.mu.Lock()
	clients := g.mqttClients
	g.mu.Unlock()
	// The slice is fixed after configuration. Admission never waits on a
	// broker write, and receipt tracking stays on the selected client.
	for _, client := range clients {
		receipt, err := client.PublishWorkflow(notice)
		if !errors.Is(err, mqttclient.ErrUnavailable) {
			return receipt, err
		}
	}
	return "", mqttclient.ErrUnavailable
}

// MQTTInputDrops is sampled only on an authenticated metrics request.
func (g *Gateway) MQTTInputDrops() mqttclient.InputDrops {
	var drops mqttclient.InputDrops
	if g == nil || Lite {
		return drops
	}
	g.mu.Lock()
	clients := g.mqttClients
	g.mu.Unlock()
	for _, client := range clients {
		client.AddInputDrops(&drops)
	}
	return drops
}

type MQTTConnection struct {
	Slot int `json:"slot"` // 0 is mqtt, 1..8 correspond to mqtt_clients in configuration order.
	mqttclient.ConnectionStatus
}

// MQTTConnections maps live clients to their running configuration slots.
// Paused entries do not own connections and must not shift later slots.
func (g *Gateway) MQTTConnections() []MQTTConnection {
	if g == nil || Lite {
		return nil
	}
	g.mu.Lock()
	cfg, clients := g.cfg, g.mqttClients
	g.mu.Unlock()
	if cfg == nil {
		return nil
	}
	hasPrimary := cfg.MQTT.Enabled() || cfg.MQTT.Disabled
	if !hasPrimary && len(cfg.MQTTClients) == 0 {
		return nil
	}
	result := make([]MQTTConnection, 0, 1+len(cfg.MQTTClients))
	appendSlot := func(slot int, entry config.MQTTConfig) {
		status := mqttclient.ConnectionStatus{State: "paused", PublishOnly: entry.PublishOnly}
		if entry.Enabled() {
			status = clients[0].ConnectionStatus()
			clients = clients[1:]
		}
		result = append(result, MQTTConnection{Slot: slot, ConnectionStatus: status})
	}
	if hasPrimary {
		appendSlot(0, cfg.MQTT)
	}
	for i, entry := range cfg.MQTTClients {
		appendSlot(i+1, entry)
	}
	return result
}

func (g *Gateway) MQTTWorkflowDeliveries() []mqttclient.Delivery {
	if g == nil || Lite {
		return nil
	}
	g.mu.Lock()
	clients := g.mqttClients
	g.mu.Unlock()
	var deliveries []mqttclient.Delivery
	for _, client := range clients {
		deliveries = append(deliveries, client.WorkflowDeliveries()...)
	}
	return deliveries
}
