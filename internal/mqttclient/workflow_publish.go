//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"streambridge/internal/config"
)

const (
	workflowWriteTimeout = time.Second
	workflowQueueTTL     = 3 * time.Second
)

type publishRequest struct {
	notice     WorkflowNotice
	topic      string
	generation uint64
	queued     time.Time
	slot       int
}

type workflowPublisher struct {
	ctx          context.Context
	client       mqtt.Client
	id           string
	topics       map[string]string
	generation   atomic.Uint64
	connectionMu sync.Mutex
	queue        chan publishRequest
	done         chan struct{}
	mu           sync.Mutex
	recent       [32]Delivery
	next         int
}

func newWorkflowPublisher(ctx context.Context, c config.MQTTConfig, options *mqtt.ClientOptions) *workflowPublisher {
	p := &workflowPublisher{
		ctx: ctx, id: c.ClientID, topics: make(map[string]string, len(c.WorkflowPublish)),
		queue: make(chan publishRequest, 8), done: make(chan struct{}),
	}
	for _, dst := range c.WorkflowPublish {
		p.topics[dst.ID] = dst.Topic
	}
	// Paho calls this synchronously before each new connection attempt. Do
	// not let a queued request cross to a replacement broker connection.
	options.SetReconnectingHandler(func(mqtt.Client, *mqtt.ClientOptions) {
		// Paho's publish channel outlives its socket. Let a bounded Publish
		// call finish before the replacement connection can read it.
		p.connectionMu.Lock()
		p.generation.Add(1)
		p.connectionMu.Unlock()
	})
	options.SetWriteTimeout(workflowWriteTimeout)
	return p
}

func (c *Client) PublishWorkflow(n WorkflowNotice) (string, error) {
	if c == nil || c.publisher == nil || c.publisher.id != n.Client {
		return "", ErrUnavailable
	}
	p := c.publisher
	topic := p.topics[n.Destination]
	if topic == "" || !n.PublishCommand.Valid() || !config.ValidWorkflowID(n.Graph) || len(n.Node) > 48 || !config.ValidAccountID(n.Node) {
		return "", ErrUnavailable
	}
	switch n.Origin {
	case "manual", "http", "mqtt", "interval", "calendar", "calendar_interval", "alert":
	default:
		return "", ErrUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	generation := p.generation.Load()
	if p.ctx.Err() != nil || !p.client.IsConnectionOpen() {
		return "", ErrUnavailable
	}
	if len(p.queue) == cap(p.queue) {
		return "", ErrQueueFull
	}
	n.Receipt = rand.Text()
	slot := p.next
	p.next = (slot + 1) % len(p.recent)
	p.recent[slot] = Delivery{Receipt: n.Receipt, Outcome: "queued"}
	// All producers hold mu; only the consumer can change the depth here.
	p.queue <- publishRequest{notice: n, topic: topic, generation: generation, queued: time.Now(), slot: slot}
	return n.Receipt, nil
}

func (c *Client) WorkflowDeliveries() []Delivery {
	if c == nil || c.publisher == nil {
		return nil
	}
	p := c.publisher
	p.mu.Lock()
	defer p.mu.Unlock()
	var recent []Delivery
	for i := 1; i <= len(p.recent); i++ {
		entry := p.recent[(p.next+len(p.recent)-i)%len(p.recent)]
		if entry.Receipt == "" {
			break
		}
		recent = append(recent, entry)
	}
	return recent
}

func (p *workflowPublisher) run() {
	defer close(p.done)
	for {
		select {
		case <-p.ctx.Done():
			p.mu.Lock()
			for len(p.queue) > 0 {
				p.finish(<-p.queue, "canceled")
			}
			p.mu.Unlock()
			return
		case req := <-p.queue:
			outcome := p.publish(req)
			p.mu.Lock()
			p.finish(req, outcome)
			p.mu.Unlock()
		}
	}
}

// Single FIFO consumer, with fewer queued requests than receipt slots. A
// pending entry can never be overwritten before its completion.
func (p *workflowPublisher) finish(req publishRequest, outcome string) {
	now := time.Now()
	entry := &p.recent[req.slot]
	entry.Outcome = outcome
	entry.FinishedMS = now.UnixMilli()
	entry.ElapsedMS = now.Sub(req.queued).Milliseconds()
}

func (p *workflowPublisher) publish(req publishRequest) string {
	if p.ctx.Err() != nil {
		return "canceled"
	}
	if time.Since(req.queued) > workflowQueueTTL {
		return "expired"
	}
	body, err := json.Marshal(struct {
		Type     string         `json:"type"`
		Time     time.Time      `json:"time"`
		Workflow WorkflowNotice `json:"workflow"`
	}{"streambridge.workflow", req.queued.UTC(), req.notice})
	if err != nil {
		return "failed"
	}
	p.connectionMu.Lock()
	defer p.connectionMu.Unlock()
	if p.ctx.Err() != nil {
		return "canceled"
	}
	if !p.client.IsConnectionOpen() || p.generation.Load() != req.generation {
		return "disconnected"
	}
	token := p.client.Publish(req.topic, 0, false, body)
	select {
	case <-p.ctx.Done():
		return "unknown"
	case <-time.After(workflowWriteTimeout):
		return "unknown"
	case <-token.Done():
		if token.Error() != nil {
			return "failed"
		}
		// QoS 0 does not acknowledge broker receipt. A disconnect during
		// Publish can also complete the token without a socket write.
		if !p.client.IsConnectionOpen() || p.generation.Load() != req.generation {
			return "unknown"
		}
		return "written"
	}
}
