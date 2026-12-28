package config

import (
	"strings"
	"testing"
)

func TestMQTTWorkflowConfigAndPermissions(t *testing.T) {
	base := MQTTConfig{Broker: "mqtts://broker.invalid", ClientID: "edge"}
	c := base
	c.WorkflowIDs = []string{}
	if !EqualMQTT(base, c) {
		t.Fatal("empty and omitted workflows must be equivalent")
	}
	c.WorkflowIDs = []string{"sensor", "status"}
	c.WorkflowRate = 32
	if err := ValidateMQTT(c); err != nil {
		t.Fatal(err)
	}
	c.WorkflowAccount = "sensor-relay"
	if err := ValidateMQTT(c); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{".", "..", "a/b", "a b", strings.Repeat("x", 129)} {
		invalid := c
		invalid.WorkflowAccount = id
		if ValidateMQTT(invalid) == nil {
			t.Fatal("invalid account reference accepted")
		}
	}
	missing := base
	missing.WorkflowAccount = "sensor-relay"
	if ValidateMQTT(missing) == nil {
		t.Fatal("scoped account requires graph IDs")
	}
	changed := c
	changed.WorkflowAccount = ""
	if EqualMQTT(c, changed) {
		t.Fatal("workflow account change ignored")
	}
	changed = c
	changed.WorkflowIDs = []string{"status", "sensor"}
	if !EqualMQTT(c, changed) {
		t.Fatal("reordered list requires restart")
	}
	changed.WorkflowRate--
	if EqualMQTT(c, changed) {
		t.Fatal("rate change ignored")
	}
	for _, ids := range [][]string{nil, {""}, {"sensor", "sensor"}, {"+"}, {"#"}, {"a/b"}, {"bad id"}, {strings.Repeat("a", 49)}, {"a", "b", "c", "d", "e", "f", "g", "h", "i"}} {
		bad := c
		bad.WorkflowIDs = ids
		if err := ValidateMQTT(bad); err == nil {
			t.Fatal("invalid allowlist or rate without IDs accepted", ids)
		}
	}
	for _, rate := range []int{-1, 33} {
		bad := c
		bad.WorkflowRate = rate
		if err := ValidateMQTT(bad); err == nil {
			t.Fatal("invalid workflow rate accepted", rate)
		}
	}
	cfg := validConfig()
	cfg.MQTT.WorkflowIDs = []string{"sensor"}
	if err := cfg.ValidateTemplate(); err == nil {
		t.Fatal("missing MQTT broker accepted")
	}
	cfg.MQTT = base
	cfg.MQTTClients = []MQTTConfig{c}
	cfg.MQTTClients[0].ClientID = "second"
	if err := cfg.ValidateTemplate(); err != nil || !cfg.HasMQTTWorkflows() {
		t.Fatal("secondary client workflow lost", err)
	}
}
