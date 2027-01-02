package config

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const WorkflowGraphLimit = 8

var workflowIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,47}$`)

var accountIDPattern = regexp.MustCompile("^[A-Za-z0-9._-]{1,128}$")

func ValidAccountID(id string) bool {
	return id != "." && id != ".." && accountIDPattern.MatchString(id)
}

func ValidWorkflowID(id string) bool { return workflowIDPattern.MatchString(id) }

// EqualMQTT compares the configured client, treating omitted and empty allow
// lists identically. Workflow order does not affect the subscribed topics.
func EqualMQTT(a, b MQTTConfig) bool {
	if a.Disabled != b.Disabled || a.Broker != b.Broker || a.ClientID != b.ClientID || a.Username != b.Username || a.Password != b.Password ||
		a.TopicPrefix != b.TopicPrefix || a.KeepAliveSeconds != b.KeepAliveSeconds || a.RecordingTriggers != b.RecordingTriggers ||
		a.SceneTriggers != b.SceneTriggers || a.WorkflowAccount != b.WorkflowAccount || a.WorkflowRate != b.WorkflowRate || len(a.WorkflowIDs) != len(b.WorkflowIDs) ||
		a.GBPlaybackTriggers != b.GBPlaybackTriggers || a.PublishTriggers != b.PublishTriggers || a.PublishOnly != b.PublishOnly ||
		len(a.WorkflowPublish) != len(b.WorkflowPublish) || len(a.VariableInputs) != len(b.VariableInputs) {
		return false
	}
	for _, id := range a.WorkflowIDs {
		if !slices.Contains(b.WorkflowIDs, id) {
			return false
		}
	}
	for _, destination := range a.WorkflowPublish {
		if !slices.Contains(b.WorkflowPublish, destination) {
			return false
		}
	}
	for _, input := range a.VariableInputs {
		if !slices.Contains(b.VariableInputs, input) {
			return false
		}
	}
	return true
}

func (c MQTTConfig) Enabled() bool { return c.Broker != "" && !c.Disabled }

func (c MQTTConfig) HasWorkflowInputs() bool {
	return len(c.WorkflowIDs) > 0 || len(c.VariableInputs) > 0
}

func (c MQTTConfig) HasWorkflowRoutes() bool {
	return c.HasWorkflowInputs() || len(c.WorkflowPublish) > 0 || c.PublishOnly || c.PublishTriggers || c.GBPlaybackTriggers || c.WorkflowRate != 0 || c.WorkflowAccount != ""
}

func (c MQTTConfig) InputPrefix() string {
	if c.TopicPrefix == "" {
		return "streambridge"
	}
	return c.TopicPrefix
}

func (c *Config) HasMQTT() bool {
	return c.MQTT.Enabled() || slices.ContainsFunc(c.MQTTClients, MQTTConfig.Enabled)
}

func (c *Config) HasMQTTWorkflows() bool {
	usesWorkflow := func(client MQTTConfig) bool { return client.Enabled() && client.HasWorkflowRoutes() }
	return usesWorkflow(c.MQTT) || slices.ContainsFunc(c.MQTTClients, usesWorkflow)
}

func (cfg *Config) validateMQTTEntry(c MQTTConfig) error {
	if c.Disabled {
		standInMQTT(&c)
	}
	for _, input := range c.VariableInputs {
		if !cfg.VariableNamespaces.Includes(input.Namespace) {
			return errUnknownVariableScope
		}
	}
	return ValidateMQTT(c)
}

func ValidateMQTT(c MQTTConfig) error {
	u, err := url.Parse(c.Broker)
	if err != nil || u.Hostname() == "" || !strings.Contains("|mqtt|tcp|mqtts|ssl|ws|wss|", "|"+strings.ToLower(u.Scheme)+"|") || u.User != nil || u.Fragment != "" {
		return errors.New("mqtt.broker must be an mqtt, mqtts, tcp, ssl, ws or wss URL without credentials")
	}
	if c.ClientID == "" || len(c.ClientID) > 128 || strings.IndexFunc(c.ClientID, unicode.IsControl) >= 0 {
		return errors.New("mqtt.client_id must contain 1-128 safe characters")
	}
	if c.Username == "" && c.Password != "" {
		return errors.New("mqtt.password requires mqtt.username")
	}
	prefix := c.InputPrefix()
	if len(prefix) > 120 || strings.ContainsAny(prefix, "+#") || strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.Contains(prefix, "//") || strings.IndexFunc(prefix, unicode.IsControl) >= 0 {
		return errors.New("mqtt.topic_prefix must be a local topic path without wildcards")
	}
	if c.KeepAliveSeconds != 0 && (c.KeepAliveSeconds < 5 || c.KeepAliveSeconds > 3600) {
		return errors.New("mqtt.keepalive_seconds must be 5-3600")
	}
	if c.WorkflowAccount != "" && (!c.HasWorkflowInputs() || !ValidAccountID(c.WorkflowAccount)) {
		return errors.New("mqtt.workflow_account requires a valid account ID and workflow_ids or variable_inputs")
	}
	if len(c.WorkflowIDs) > WorkflowGraphLimit {
		return errors.New("mqtt.workflow_ids allows at most 8 workflows per client")
	}
	if c.WorkflowRate < 0 || c.WorkflowRate > 32 || c.WorkflowRate > 0 && !c.HasWorkflowInputs() {
		return errors.New("mqtt.workflow_rate requires workflow_ids or variable_inputs and must be 0-32")
	}
	seen := make(map[string]bool, len(c.WorkflowIDs))
	for _, id := range c.WorkflowIDs {
		if !ValidWorkflowID(id) || seen[id] {
			return errors.New("mqtt.workflow_ids must contain distinct valid workflow IDs")
		}
		seen[id] = true
	}
	if c.GBPlaybackTriggers && (c.WorkflowAccount == "" || len(c.WorkflowIDs) == 0) {
		return errors.New("mqtt.gb_playback_triggers requires workflow_account and workflow_ids")
	}
	if c.PublishTriggers && (c.WorkflowAccount == "" || len(c.WorkflowIDs) == 0) {
		return errors.New("mqtt.publish_triggers requires workflow_account and workflow_ids")
	}
	if c.PublishOnly && (len(c.WorkflowPublish) == 0 || c.RecordingTriggers || c.SceneTriggers || c.HasWorkflowInputs()) {
		return errors.New("mqtt.publish_only requires workflow_publish and cannot enable inbound commands")
	}
	if err := validateMQTTVariableInputs(c); err != nil {
		return err
	}
	return validateMQTTPublish(c)
}

func validateMQTTVariableInputs(c MQTTConfig) error {
	if len(c.VariableInputs) == 0 {
		return nil
	}
	if c.WorkflowAccount == "" || len(c.VariableInputs) > 8 {
		return errors.New("mqtt.variable_inputs requires workflow_account and allows at most 8 inputs")
	}
	if len(c.WorkflowIDs) == 0 && (c.RecordingTriggers || c.SceneTriggers) {
		return errors.New("mqtt.recording_triggers and scene_triggers require workflow_ids for an account-bound client")
	}
	seen := make(map[string]bool, len(c.VariableInputs))
	for _, input := range c.VariableInputs {
		if !ValidWorkflowID(input.ID) || seen[input.ID] {
			return errors.New("mqtt.variable_inputs requires distinct valid input IDs")
		}
		seen[input.ID] = true
		if !ValidVariableNamespace(input.Namespace) || !ValidVariableGrantKey(input.Key) {
			return errors.New("mqtt.variable_inputs requires an exact namespace and key")
		}
		if input.TTLSeconds < 1 || input.TTLSeconds > 86400 {
			return errors.New("mqtt.variable_inputs ttl_seconds must be 1-86400")
		}
		switch input.Type {
		case "string", "number", "bool", "object", "array", "null":
		default:
			return errors.New("mqtt.variable_inputs requires a supported variable type")
		}
	}
	return nil
}

func validateMQTTPublish(c MQTTConfig) error {
	if len(c.WorkflowPublish) == 0 {
		return nil
	}
	if len(c.WorkflowPublish) > 8 || !ValidAccountID(c.ClientID) {
		return errors.New("mqtt.workflow_publish requires a valid client_id and allows at most 8 destinations")
	}
	ids := make(map[string]bool, len(c.WorkflowPublish))
	topics := make(map[string]bool, len(c.WorkflowPublish))
	for _, dst := range c.WorkflowPublish {
		if !ValidWorkflowID(dst.ID) || ids[dst.ID] || topics[dst.Topic] || !validMQTTOutputTopic(dst.Topic) {
			return errors.New("mqtt.workflow_publish requires unique aliases and fixed topics without wildcards")
		}
		if !c.PublishOnly && mqttTopicUnder(dst.Topic, c.InputPrefix()) {
			return errors.New("mqtt.workflow_publish must be outside all MQTT input prefixes")
		}
		ids[dst.ID], topics[dst.Topic] = true, true
	}
	return nil
}

func validMQTTOutputTopic(topic string) bool {
	if len(topic) > 192 {
		return false
	}
	for segment := range strings.SplitSeq(topic, "/") {
		if !ValidAccountID(segment) {
			return false
		}
	}
	return true
}

func mqttTopicUnder(topic, prefix string) bool {
	return topic == prefix || strings.HasPrefix(topic, prefix+"/")
}

func (c *Config) validateMQTTOutputRoutes() error {
	clients := slices.Concat([]MQTTConfig{c.MQTT}, c.MQTTClients)
	for i, publisher := range clients {
		if len(publisher.WorkflowPublish) == 0 {
			continue
		}
		for j, other := range clients {
			if i == j || other.Broker == "" && !other.HasWorkflowRoutes() {
				continue
			}
			if publisher.ClientID == other.ClientID {
				return errors.New("mqtt workflow publisher client_id must be unique across all broker configurations")
			}
			if other.PublishOnly {
				continue
			}
			for _, dst := range publisher.WorkflowPublish {
				if mqttTopicUnder(dst.Topic, other.InputPrefix()) {
					return errors.New("mqtt.workflow_publish must be outside all MQTT input prefixes")
				}
			}
		}
	}
	return nil
}
