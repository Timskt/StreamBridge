package config

import (
	"errors"
	"net/url"
	"strings"
)

func ValidateWebhook(cfg WebhookConfig) error {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("webhook.endpoint must be an HTTP(S) URL without embedded credentials")
	}
	if cfg.TimeoutSeconds < 1 || cfg.TimeoutSeconds > 30 || cfg.QueueSize < 1 || cfg.QueueSize > 4096 {
		return errors.New("webhook timeout must be 1-30 seconds and queue_size 1-4096")
	}
	if cfg.MaxRetries < 0 || cfg.MaxRetries > 3 {
		return errors.New("webhook.max_retries must be 0-3")
	}
	if strings.ContainsAny(cfg.Secret, "\r\n") || len(cfg.Secret) > 4096 {
		return errors.New("webhook.secret is invalid")
	}
	return nil
}

func (h *WebhookConfig) applyDefaults() {
	if h.Endpoint == "" {
		return
	}
	if h.TimeoutSeconds == 0 {
		h.TimeoutSeconds = 5
	}
	if h.QueueSize == 0 {
		h.QueueSize = 64
	}
}

func (c *Config) HasWebhooks() bool {
	return c.Webhook.Endpoint != "" || len(c.Webhooks) > 0
}
