package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

type Client struct {
	ctx              context.Context
	cancel           context.CancelFunc
	queue            chan status.Alert
	endpoint, secret string
	http             *http.Client
	done             chan struct{}
	sent             atomic.Uint64
	failed           atomic.Uint64
	dropped          atomic.Uint64
}

type Snapshot struct {
	Pending  int    `json:"pending"`
	Capacity int    `json:"capacity"`
	Sent     uint64 `json:"sent"`
	Failed   uint64 `json:"failed"`
	Dropped  uint64 `json:"dropped"`
}

type event struct {
	Type  string       `json:"type"`
	Time  time.Time    `json:"time"`
	Alert status.Alert `json:"alert"`
}

func New(parent context.Context, cfg config.WebhookConfig) (*Client, error) {
	if cfg.Endpoint == "" {
		return nil, nil
	}
	if err := config.ValidateWebhook(cfg); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	c := &Client{ctx: ctx, cancel: cancel, queue: make(chan status.Alert, cfg.QueueSize), endpoint: cfg.Endpoint, secret: cfg.Secret, http: &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, done: make(chan struct{})}
	go c.run()
	return c, nil
}

func (c *Client) Notify(alert status.Alert) {
	if c == nil {
		return
	}
	select {
	case <-c.ctx.Done():
		return
	case c.queue <- alert:
	default:
		c.dropped.Add(1)
	}
}

func (c *Client) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	return Snapshot{Pending: len(c.queue), Capacity: cap(c.queue), Sent: c.sent.Load(), Failed: c.failed.Load(), Dropped: c.dropped.Load()}
}

func (c *Client) run() {
	defer close(c.done)
	for {
		if c.ctx.Err() != nil {
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case alert := <-c.queue:
			if c.ctx.Err() != nil {
				return
			}
			c.send(alert)
		}
	}
}

func (c *Client) send(alert status.Alert) {
	data, err := json.Marshal(event{Type: "streambridge.alert", Time: time.Now().UTC(), Alert: alert})
	if err != nil {
		c.failure("encode", 0)
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, c.http.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
	if err != nil {
		c.failure("request", 0)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "StreamBridge/alert")
	if c.secret != "" {
		mac := hmac.New(sha256.New, []byte(c.secret))
		_, _ = mac.Write(data)
		req.Header.Set("X-StreamBridge-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	res, err := c.http.Do(req)
	if res != nil && res.Body != nil {
		defer res.Body.Close()
	}
	if err != nil {
		c.failure("transport", 0)
		return
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		c.failure("http_status", res.StatusCode)
		return
	}
	c.sent.Add(1)
}

func (c *Client) failure(reason string, statusCode int) {
	c.failed.Add(1)
	if statusCode != 0 {
		slog.Warn("Webhook alert delivery failed", "reason", reason, "status", statusCode)
		return
	}
	slog.Warn("Webhook alert delivery failed", "reason", reason)
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	c.cancel()
	<-c.done
}
