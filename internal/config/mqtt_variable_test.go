package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestMQTTVariableInputValidation(t *testing.T) {
	input := MQTTVariableInput{ID: "room", Namespace: "user.line", Key: "室温", Type: "number", TTLSeconds: 60}
	client := MQTTConfig{
		ClientID: "edge", Broker: "mqtts://broker.invalid", WorkflowAccount: "sensor", WorkflowRate: 8,
		VariableInputs: []MQTTVariableInput{input},
	}
	if err := ValidateMQTT(client); err != nil || !client.HasWorkflowInputs() || !client.HasWorkflowRoutes() {
		t.Fatal("direct-only route rejected", err)
	}
	for _, kind := range []string{"string", "number", "bool", "null", "object", "array"} {
		copy := input
		copy.Type = kind
		client.VariableInputs = []MQTTVariableInput{copy}
		if err := ValidateMQTT(client); err != nil {
			t.Fatal(kind, err)
		}
	}
	client.VariableInputs = []MQTTVariableInput{input}
	for name, mutate := range map[string]func(*MQTTConfig){
		"missing account": func(c *MQTTConfig) { c.WorkflowAccount = "" },
		"sender": func(c *MQTTConfig) {
			c.PublishOnly = true
			c.WorkflowPublish = []MQTTDestination{{ID: "ops", Topic: "out/news"}}
		},
		"gb":           func(c *MQTTConfig) { c.GBPlaybackTriggers = true },
		"publish":      func(c *MQTTConfig) { c.PublishTriggers = true },
		"scene":        func(c *MQTTConfig) { c.SceneTriggers = true },
		"record":       func(c *MQTTConfig) { c.RecordingTriggers = true },
		"count":        func(c *MQTTConfig) { c.VariableInputs = make([]MQTTVariableInput, 9) },
		"duplicate":    func(c *MQTTConfig) { c.VariableInputs = append(c.VariableInputs, input) },
		"wildcard":     func(c *MQTTConfig) { c.VariableInputs[0].ID = "+" },
		"namespace":    func(c *MQTTConfig) { c.VariableInputs[0].Namespace = "business:other" },
		"key":          func(c *MQTTConfig) { c.VariableInputs[0].Key = "" },
		"key wildcard": func(c *MQTTConfig) { c.VariableInputs[0].Key = "*" },
		"key control":  func(c *MQTTConfig) { c.VariableInputs[0].Key = "x\n" },
		"key bytes":    func(c *MQTTConfig) { c.VariableInputs[0].Key = strings.Repeat("温", 43) },
		"type":         func(c *MQTTConfig) { c.VariableInputs[0].Type = "int" },
		"zero TTL":     func(c *MQTTConfig) { c.VariableInputs[0].TTLSeconds = 0 },
		"long TTL":     func(c *MQTTConfig) { c.VariableInputs[0].TTLSeconds = 86401 },
	} {
		bad := client
		bad.VariableInputs = slices.Clone(client.VariableInputs)
		mutate(&bad)
		if ValidateMQTT(bad) == nil || EqualMQTT(client, bad) {
			t.Error("accepted or ignored invalid MQTT variable input", name)
		}
	}
	other := input
	other.ID, other.Namespace, other.Key, other.TTLSeconds = "status", "business", "temp", 86400
	client.VariableInputs = append(client.VariableInputs, other)
	client.WorkflowIDs = []string{"room"}
	client.SceneTriggers = true
	reordered := client
	reordered.VariableInputs = []MQTTVariableInput{other, input}
	if err := ValidateMQTT(client); err != nil || !EqualMQTT(client, reordered) {
		t.Fatal("reordering direct routes or sharing IDs with a graph must be valid", err)
	}
	for _, primary := range []bool{true, false} {
		cfg := validConfig()
		client.Disabled = true
		if primary {
			cfg.MQTT = client
		} else {
			cfg.MQTTClients = []MQTTConfig{client}
		}
		if err := cfg.ValidateTemplate(); !errors.Is(err, errUnknownVariableScope) {
			t.Fatal("dangling custom scope accepted for a paused input", err)
		}
		cfg.VariableNamespaces = VariableScopes{input.Namespace}
		if err := cfg.ValidateTemplate(); err != nil || cfg.HasMQTTWorkflows() {
			t.Fatal("paused mapping must survive with no running consumer", err)
		}
	}
}
