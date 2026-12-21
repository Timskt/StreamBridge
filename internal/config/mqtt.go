package config

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
)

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
	return nil
}
