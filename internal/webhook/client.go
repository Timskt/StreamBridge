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
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

type Client struct {
	spool                          *spool
	backlog                        atomic.Int32
	replayed, spoolErrors, expired atomic.Uint64
	maxRetries                     int
	retried                        atomic.Uint64
	ctx                            context.Context
	cancel                         context.CancelFunc
	queueMu                        sync.Mutex
	queue                          chan notification
	workflowReceiver               string
	endpoint, secret               string
	http                           *http.Client
	done                           chan struct{}
	resultsMu                      sync.Mutex
	results                        [16]Delivery
	sent                           uint64
	failed                         uint64
	dropped                        atomic.Uint64
}

// The optional receipt is generated locally, never supplied by a caller.
// Never retain URLs, bodies, headers, alert details or external event IDs.
type Delivery struct {
	Receipt    string `json:"receipt,omitempty"`
	FinishedMS int64  `json:"finished_ms"`
	ElapsedMS  int64  `json:"elapsed_ms"`
	Attempts   int    `json:"attempts"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Outcome    string `json:"outcome"`
}

type Snapshot struct {
	ID             string     `json:"id,omitempty"`
	WorkflowEvents bool       `json:"workflow_events,omitempty"`
	Disabled       bool       `json:"disabled,omitempty"`
	Spooling       bool       `json:"spooling,omitempty"`
	Backlog        int32      `json:"backlog,omitempty"`
	Replayed       uint64     `json:"replayed,omitempty"`
	SpoolErrors    uint64     `json:"spool_errors,omitempty"`
	Expired        uint64     `json:"expired,omitempty"`
	Recent         []Delivery `json:"recent,omitempty"`
	Retried        uint64     `json:"retried"`
	Pending        int        `json:"pending"`
	Capacity       int        `json:"capacity"`
	Sent           uint64     `json:"sent"`
	Failed         uint64     `json:"failed"`
	Dropped        uint64     `json:"dropped"`
}

type event struct {
	Type     string          `json:"type"`
	Time     time.Time       `json:"time"`
	Alert    status.Alert    `json:"alert"`
	Workflow *WorkflowNotice `json:"workflow,omitempty"`
}

func (item event) marshal() ([]byte, error) {
	if item.Workflow == nil {
		return json.Marshal(item)
	}
	return json.Marshal(struct {
		Type     string         `json:"type"`
		Time     time.Time      `json:"time"`
		Workflow WorkflowNotice `json:"workflow"`
	}{item.Type, item.Time, *item.Workflow})
}

type notification struct {
	alert    status.Alert
	workflow *WorkflowNotice
}

func New(parent context.Context, cfg config.WebhookConfig) (*Client, error) {
	return NewWithSpool(parent, cfg, nil, 0)
}

func NewWithSpool(parent context.Context, cfg config.WebhookConfig, root *os.Root, slot int) (*Client, error) {
	start, err := PrepareWithSpool(parent, cfg, root, slot)
	if err != nil || start == nil {
		return nil, err
	}
	return start(), nil
}

// PrepareWithSpool validates the receiver without consuming its delivery
// journal or starting a sender before its configuration is committed.
func PrepareWithSpool(parent context.Context, cfg config.WebhookConfig, root *os.Root, slot int) (func() *Client, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	if err := config.ValidateWebhook(cfg); err != nil {
		return nil, err
	}
	return func() *Client {
		return startWithSpool(parent, cfg, root, slot)
	}, nil
}

func startWithSpool(parent context.Context, cfg config.WebhookConfig, root *os.Root, slot int) *Client {
	transport := http.DefaultTransport
	var closeIdle func()
	if base, ok := transport.(*http.Transport); ok {
		owned := base.Clone()
		owned.MaxIdleConns = 1
		owned.MaxIdleConnsPerHost = 1
		transport, closeIdle = owned, owned.CloseIdleConnections
	}
	ctx, cancel := context.WithCancel(parent)
	c := &Client{
		ctx: ctx, cancel: cancel, queue: make(chan notification, cfg.QueueSize),
		endpoint: cfg.Endpoint, secret: cfg.Secret, maxRetries: cfg.MaxRetries,
		http: &http.Client{
			Transport:     transport,
			Timeout:       time.Duration(cfg.TimeoutSeconds) * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		done: make(chan struct{}),
	}
	if cfg.WorkflowEvents {
		c.workflowReceiver = cfg.ID
	}
	if root != nil {
		saved, err := loadSpool(root, slot, cfg.Endpoint, cfg.Secret)
		if err != nil {
			// Keep live delivery and media available. Preserve the original
			// journal for operator review rather than replacing it.
			c.spoolErrors.Add(1)
			slog.Warn("Webhook replay disabled", "slot", slot)
		} else {
			c.spool = saved
			c.backlog.Store(int32(len(c.spool.items)))
		}
	}
	go func() {
		defer close(c.done)
		if closeIdle != nil {
			defer closeIdle()
		}
		c.run()
	}()
	return c
}

func (c *Client) Notify(alert status.Alert) {
	_ = c.enqueue(notification{alert: alert})
}

func (c *Client) enqueue(item notification) error {
	if c == nil {
		return ErrUnavailable
	}
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.ctx.Err() != nil {
		return ErrUnavailable
	}
	select {
	case <-c.ctx.Done():
		return ErrUnavailable
	case c.queue <- item:
		return nil
	default:
		c.dropped.Add(1)
		return ErrQueueFull
	}
}

func (c *Client) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	c.resultsMu.Lock()
	defer c.resultsMu.Unlock()
	total := c.sent + c.failed
	recent := make([]Delivery, min(total, uint64(len(c.results))))
	for i := range recent {
		recent[i] = c.results[(total-1-uint64(i))%uint64(len(c.results))]
	}
	return Snapshot{
		Spooling: c.spool != nil, Backlog: c.backlog.Load(), Replayed: c.replayed.Load(),
		SpoolErrors: c.spoolErrors.Load(), Expired: c.expired.Load(), Retried: c.retried.Load(),
		Pending: len(c.queue), Capacity: cap(c.queue), Sent: c.sent, Failed: c.failed,
		Dropped: c.dropped.Load(), Recent: recent,
	}
}

func (c *Client) run() {
	defer c.discardQueue()
	var retry <-chan time.Time
	if c.spool != nil {
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		retry = timer.C
		c.replayOne()
	}
	for {
		if c.ctx.Err() != nil {
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case <-retry:
			c.replayOne()
		case queued := <-c.queue:
			if c.ctx.Err() != nil {
				c.dropped.Add(1)
				return
			}
			item := event{Type: "streambridge.alert", Time: time.Now().UTC(), Alert: queued.alert, Workflow: queued.workflow}
			if queued.workflow != nil {
				item.Type = "streambridge.workflow"
			}
			if result, next := c.send(item); result == deliveryDeferred && c.spool != nil {
				c.storeFailure(pendingEvent{event: item, NotBefore: next})
			}
		}
	}
}

func (c *Client) discardQueue() {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	remaining := len(c.queue)
	for range remaining {
		<-c.queue
	}
	c.dropped.Add(uint64(remaining))
}

type deliveryResult uint8

const (
	deliveryRejected deliveryResult = iota
	deliveryDeferred
	deliverySent
)

func (c *Client) send(item event) (deliveryResult, time.Time) {
	start := time.Now()
	var receipt string
	if item.Workflow != nil {
		receipt = item.Workflow.Receipt
	}
	data, err := item.marshal()
	if err != nil {
		c.finish(start, 0, "encode", 0, receipt)
		return deliveryRejected, time.Time{}
	}
	var signature, key string
	if c.secret != "" {
		mac := hmac.New(sha256.New, []byte(c.secret))
		_, _ = mac.Write(data)
		signature = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	if receipt != "" {
		key = receipt
	} else if c.maxRetries > 0 || c.spool != nil {
		digest := sha256.Sum256(data)
		key = hex.EncodeToString(digest[:])
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
		if err != nil {
			c.finish(start, attempt, "request", 0, receipt)
			return deliveryRejected, time.Time{}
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
				c.finish(start, attempt+1, "sent", code, receipt)
				return deliverySent, time.Time{}
			}
		}
		delay, retry := retryDelay(code, retryAfter, attempt)
		next := time.Now().UTC().Add(delay)
		if c.ctx.Err() != nil && retry {
			return deliveryDeferred, next
		}
		if !retry || attempt >= c.maxRetries {
			if err != nil {
				c.finish(start, attempt+1, "transport", 0, receipt)
			} else {
				c.finish(start, attempt+1, "http_status", code, receipt)
			}
			if retry {
				return deliveryDeferred, next
			}
			return deliveryRejected, time.Time{}
		}
		select {
		case <-c.ctx.Done():
			return deliveryDeferred, next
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

func (c *Client) finish(start time.Time, attempts int, reason string, statusCode int, receipt string) {
	now := time.Now()
	result := Delivery{Receipt: receipt, FinishedMS: now.UnixMilli(), ElapsedMS: now.Sub(start).Milliseconds(), Attempts: attempts, HTTPStatus: statusCode, Outcome: reason}
	c.resultsMu.Lock()
	c.results[(c.sent+c.failed)%uint64(len(c.results))] = result
	if reason == "sent" {
		c.sent++
		c.resultsMu.Unlock()
		return
	}
	c.failed++
	c.resultsMu.Unlock()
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
