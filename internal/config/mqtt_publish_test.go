package config

import (
	"strings"
	"testing"
)

func TestMQTTWorkflowPublishConfig(t *testing.T) {
	cfg := validConfig()
	publisher := MQTTConfig{Broker: "tcp://127.0.0.1:1883", ClientID: "edge", WorkflowPublish: []MQTTDestination{
		{ID: "ops", Topic: "outgoing/ops"}, {ID: "team", Topic: "outgoing/team"},
	}}
	cfg.MQTT = publisher
	if err := cfg.ValidateTemplate(); err != nil || !cfg.HasMQTTWorkflows() {
		t.Fatal("valid output configuration", err)
	}
	other := publisher
	other.WorkflowPublish = []MQTTDestination{publisher.WorkflowPublish[1], publisher.WorkflowPublish[0]}
	if !EqualMQTT(publisher, other) {
		t.Fatal("destination order changed the effective configuration")
	}
	other.WorkflowPublish[1].Topic = "outgoing/updated"
	if EqualMQTT(publisher, other) {
		t.Fatal("topic edit did not require a restart")
	}
	bad := publisher
	bad.PublishTriggers = true
	if ValidateMQTT(bad) == nil || EqualMQTT(bad, publisher) {
		t.Fatal("unbound MQTT publish trigger accepted")
	}
	bad.WorkflowAccount, bad.WorkflowIDs = "service", []string{"alarm"}
	if err := ValidateMQTT(bad); err != nil {
		t.Fatal(err)
	}
	outputOnly := publisher
	outputOnly.PublishOnly = true
	if err := ValidateMQTT(outputOnly); err != nil || EqualMQTT(outputOnly, publisher) {
		t.Fatal("publish-only did not validate or require restart", err)
	}
	outputOnly.WorkflowPublish = nil
	if ValidateMQTT(outputOnly) == nil {
		t.Fatal("publish-only without destinations accepted")
	}
	outputOnly = bad
	outputOnly.PublishOnly = true
	if ValidateMQTT(outputOnly) == nil {
		t.Fatal("publish-only with inbound workflows accepted")
	}
	bad.ClientID = "not/a/client"
	if ValidateMQTT(bad) == nil {
		t.Fatal("ambiguous client ID accepted")
	}
	for _, topic := range []string{"", "outgoing/ops", "out/+", "out/#", "out/*", "out//item", "out/..", "out/.", "out/$SYS", "out/http://example", "x/y/", "/other", "streambridge", "streambridge/workflow/sensor/trigger", "out/line\n", strings.Repeat("a", 99) + "/" + strings.Repeat("b", 99)} {
		bad := publisher
		bad.WorkflowPublish = []MQTTDestination{publisher.WorkflowPublish[0], {ID: "alias", Topic: topic}}
		if ValidateMQTT(bad) == nil {
			t.Fatalf("topic %q accepted", topic)
		}
	}
	for _, destinations := range [][]MQTTDestination{
		{{ID: "bad/alias", Topic: "result"}},
		{{ID: "ops", Topic: "outgoing/a"}, {ID: "ops", Topic: "outgoing/b"}},
		make([]MQTTDestination, 9),
	} {
		bad := publisher
		bad.WorkflowPublish = destinations
		if ValidateMQTT(bad) == nil {
			t.Fatal("invalid publisher list accepted")
		}
	}
	cfg.MQTTClients = []MQTTConfig{{ClientID: "edge", Broker: "tcp://127.0.0.1:1884", TopicPrefix: "other"}}
	if cfg.ValidateTemplate() == nil {
		t.Fatal("publisher client ID ambiguous across brokers")
	}
	cfg.MQTTClients[0].ClientID = "reader"
	cfg.MQTTClients[0].TopicPrefix = "outgoing"
	if cfg.ValidateTemplate() == nil {
		t.Fatal("publish into another input prefix accepted")
	}
	cfg.MQTTClients[0].TopicPrefix = "out"
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal("separate namespace rejected", err)
	}
	cfg.MQTT = MQTTConfig{WorkflowPublish: publisher.WorkflowPublish}
	if cfg.ValidateTemplate() == nil {
		t.Fatal("publish destinations without broker accepted")
	}
}
