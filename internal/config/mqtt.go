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
		a.SceneTriggers != b.SceneTriggers || a.WorkflowAccount != b.WorkflowAccount || a.WorkflowRate != b.WorkflowRate || len(a.WorkflowIDs) != len(b.WorkflowIDs) {
		return false
	}
	for _, id := range a.WorkflowIDs {
		if !slices.Contains(b.WorkflowIDs, id) {
			return false
		}
	}
	return true
}

func (c MQTTConfig) Enabled() bool { return c.Broker != "" && !c.Disabled }

func (c *Config) HasMQTT() bool {
	return c.MQTT.Enabled() || slices.ContainsFunc(c.MQTTClients, MQTTConfig.Enabled)
}

func (c *Config) HasMQTTWorkflows() bool {
	if c.MQTT.Enabled() && len(c.MQTT.WorkflowIDs) > 0 {
		return true
	}
	for _, client := range c.MQTTClients {
		if client.Enabled() && len(client.WorkflowIDs) > 0 {
			return true
		}
	}
	return false
}

func validateMQTTEntry(c MQTTConfig) error {
	if c.Disabled {
		standInMQTT(&c)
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
	prefix := c.TopicPrefix
	if prefix == "" {
		prefix = "streambridge"
	}
	if len(prefix) > 120 || strings.ContainsAny(prefix, "+#") || strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.Contains(prefix, "//") || strings.IndexFunc(prefix, unicode.IsControl) >= 0 {
		return errors.New("mqtt.topic_prefix must be a local topic path without wildcards")
	}
	if c.KeepAliveSeconds != 0 && (c.KeepAliveSeconds < 5 || c.KeepAliveSeconds > 3600) {
		return errors.New("mqtt.keepalive_seconds must be 5-3600")
	}
	if c.WorkflowAccount != "" && (len(c.WorkflowIDs) == 0 || !ValidAccountID(c.WorkflowAccount)) {
		return errors.New("mqtt.workflow_account requires a valid account ID and workflow_ids")
	}
	if len(c.WorkflowIDs) > WorkflowGraphLimit {
		return errors.New("mqtt.workflow_ids allows at most 8 workflows per client")
	}
	if c.WorkflowRate < 0 || c.WorkflowRate > 32 || c.WorkflowRate > 0 && len(c.WorkflowIDs) == 0 {
		return errors.New("mqtt.workflow_rate requires workflow_ids and must be 0-32")
	}
	seen := make(map[string]bool, len(c.WorkflowIDs))
	for _, id := range c.WorkflowIDs {
		if !ValidWorkflowID(id) || seen[id] {
			return errors.New("mqtt.workflow_ids must contain distinct valid workflow IDs")
		}
		seen[id] = true
	}
	return nil
}
