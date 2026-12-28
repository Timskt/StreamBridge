package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

type Client struct {
	maxRetries       int
	retried          atomic.Uint64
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
	Retried  uint64 `json:"retried"`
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
	c := &Client{
		ctx: ctx, cancel: cancel, queue: make(chan status.Alert, cfg.QueueSize),
		endpoint: cfg.Endpoint, secret: cfg.Secret, maxRetries: cfg.MaxRetries,
		http: &http.Client{
			Timeout:       time.Duration(cfg.TimeoutSeconds) * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		done: make(chan struct{}),
	}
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
	return Snapshot{Retried: c.retried.Load(), Pending: len(c.queue), Capacity: cap(c.queue), Sent: c.sent.Load(), Failed: c.failed.Load(), Dropped: c.dropped.Load()}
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
	var signature, key string
	if c.secret != "" {
		mac := hmac.New(sha256.New, []byte(c.secret))
		_, _ = mac.Write(data)
		signature = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	if c.maxRetries > 0 {
		digest := sha256.Sum256(data)
		key = hex.EncodeToString(digest[:])
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
		if err != nil {
			c.failure("request", 0)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "StreamBridge/alert")
		if signature != "" {
			req.Header.Set("X-StreamBridge-Signature", signature)
		}
		if key != "" {
			req.Header.Set("X-StreamBridge-Event-ID", key)
		}
		if attempt > 0 {
			c.retried.Add(1)
		}
		res, err := c.http.Do(req)
		code := 0
		var retryAfter string
		if err == nil {
			code = res.StatusCode
			retryAfter = res.Header.Get("Retry-After")
			// Drain small acknowledgements to reuse the connection, with a
			// strict read limit and the per-attempt client deadline.
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
			res.Body.Close()
			if code >= 200 && code < 300 {
				c.sent.Add(1)
				return
			}
		}
		if c.ctx.Err() != nil {
			return
		}
		delay, retry := retryDelay(code, retryAfter, attempt)
		if !retry || attempt >= c.maxRetries {
			if err != nil {
				c.failure("transport", 0)
			} else {
				c.failure("http_status", code)
			}
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func retryDelay(code int, retryAfter string, attempt int) (time.Duration, bool) {
	switch code {
	case 0, 408, 429, 500, 502, 503, 504:
	default:
		return 0, false
	}
	delay := 500 * time.Millisecond << attempt
	if retryAfter != "" {
		if seconds, err := strconv.ParseUint(retryAfter, 10, 63); err == nil {
			if seconds > 30 {
				return 0, false
			}
			delay = max(delay, time.Duration(seconds)*time.Second)
		} else if until, err := http.ParseTime(retryAfter); err == nil {
			delay = max(delay, time.Until(until))
		} else {
			return 0, false
		}
	}
	return delay, delay <= 30*time.Second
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
