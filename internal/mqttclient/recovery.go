//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	initialRetry        = 5 * time.Second
	maxBackoff          = 10 * time.Second
	subscriptionTimeout = 5 * time.Second
)

type retryDelay struct {
	last  time.Time
	delay time.Duration
}

// Match Paho's separate windows for repeated losses and failed reconnects.
// A healthy interval clears each window independently.
func (d *retryDelay) next(now time.Time, grace, first time.Duration) time.Duration {
	if d.last.IsZero() || now.Sub(d.last) > d.delay+grace {
		d.delay = first
	} else {
		d.delay = min(maxBackoff, max(time.Second, d.delay*2))
	}
	d.last = now
	return d.delay
}

type brokerConnection struct {
	ctx     context.Context
	client  mqtt.Client
	topics  map[string]byte
	receive mqtt.MessageHandler

	// Serialize startup, the Paho connection-lost callback and shutdown.
	// Readers only take mu, never the lock held across I/O or backoff.
	session       sync.Mutex
	loss, failure retryDelay
	unavailable   time.Time
	mu            sync.Mutex
	status        ConnectionStatus
	handshake     net.Conn
}

func (c *Client) startBroker(ctx context.Context, options *mqtt.ClientOptions) {
	b := &c.broker
	b.ctx = ctx
	b.status = ConnectionStatus{State: "connecting", PublishOnly: len(b.topics) == 0}
	// Paho 1.5.2 sleeps without a cancellation check before the first
	// reconnect dial. Use one-shot Connect and the existing loss callback
	// so shutdown cancels either wait and idle sessions need no watcher.
	options.SetAutoReconnect(false).SetConnectRetry(false)
	options.SetConnectionLostHandler(func(mqtt.Client, error) { c.connect(true) })
	if options.CustomOpenConnectionFn == nil {
		options.SetCustomOpenConnectionFn(b.open)
	}
	b.client = mqtt.NewClient(options)
	if c.publisher != nil {
		c.publisher.client = b.client
	}
	go c.connect(false)
}

func (c *Client) ConnectionStatus() ConnectionStatus {
	b := &c.broker
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *brokerConnection) report(s ConnectionStatus) {
	b.mu.Lock()
	b.status = s
	b.mu.Unlock()
}

func (b *brokerConnection) close() {
	b.session.Lock()
	defer b.session.Unlock()
	b.client.Disconnect(250)
	b.mu.Lock()
	b.status.State = "stopped"
	b.status.NextRetryMS = 0
	b.mu.Unlock()
}

func (b *brokerConnection) attempt() (net.Conn, error) {
	token := b.client.Connect()
	select {
	case <-b.ctx.Done():
	case <-token.Done():
	}
	b.mu.Lock()
	conn := b.handshake
	b.handshake = nil
	b.mu.Unlock()
	if err := b.ctx.Err(); err != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, err
	}
	return conn, token.Error()
}

func (c *Client) connect(reconnect bool) {
	b := &c.broker
	b.session.Lock()
	defer b.session.Unlock()
	if b.ctx.Err() != nil {
		return
	}
	s := c.ConnectionStatus()
	var delay time.Duration
	var conn net.Conn
	if reconnect {
		now := time.Now()
		s.Disconnects++
		s.LastDisconnectMS = now.UnixMilli()
		if b.unavailable.IsZero() {
			b.unavailable = now
		}
		delay = b.loss.next(now, 6*time.Second, 0)
		slog.Warn("MQTT disconnected")
	}
	for {
		if delay > 0 {
			s.State = "backoff"
			s.NextRetryMS = time.Now().Add(delay).UnixMilli()
			b.report(s)
			select {
			case <-b.ctx.Done():
				return
			case <-time.After(delay):
			}
		}
		if reconnect && c.publisher != nil {
			c.publisher.beforeReconnect()
		}
		if b.ctx.Err() != nil {
			return
		}
		s.State = "connecting"
		s.NextRetryMS = 0
		s.Attempts++
		s.LastAttemptMS = time.Now().UnixMilli()
		b.report(s)
		var err error
		conn, err = b.attempt()
		if err == nil {
			break
		}
		if b.ctx.Err() != nil {
			return
		}
		now := time.Now()
		if b.unavailable.IsZero() {
			b.unavailable = now
		}
		s.ConnectFailures++
		s.LastFailure = "connect"
		s.LastFailureMS = now.UnixMilli()
		delay = initialRetry
		if reconnect {
			delay = b.failure.next(now, 10*time.Second, time.Second)
		}
	}
	s.LastConnectedMS = time.Now().UnixMilli()
	if reconnect {
		s.Reconnects++
	}
	s.State = "connected"
	b.report(s)
	if !s.PublishOnly && !b.subscribe(&s, conn) {
		return
	}
	if b.ctx.Err() != nil || !b.client.IsConnectionOpen() {
		return
	}
	s.State = "ready"
	if !b.unavailable.IsZero() {
		now := time.Now()
		s.LastRecoveredMS = now.UnixMilli()
		s.RecoveryDurationMS = now.Sub(b.unavailable).Milliseconds()
		b.unavailable = time.Time{}
	}
	b.report(s)
}

func (b *brokerConnection) subscribe(s *ConnectionStatus, conn net.Conn) bool {
	if b.ctx.Err() != nil || !b.client.IsConnectionOpen() {
		return false
	}
	s.State = "subscribing"
	b.report(*s)
	token := b.client.SubscribeMultiple(b.topics, b.receive)
	select {
	case <-b.ctx.Done():
		return false
	case <-time.After(subscriptionTimeout):
		// A concurrent loss can finish cleaning Paho's pending token map
		// before SubscribeMultiple registers this token. Release the session
		// lock for the loss callback even if that token will never complete.
		if b.ctx.Err() != nil || !b.client.IsConnectionOpen() {
			return false
		}
		b.subscriptionFailed(s, "timeout")
		slog.Warn("MQTT subscription timed out")
		// A late SUBACK can still complete the original subscription. A
		// live socket alone cannot prove the subscriptions are active.
		// Expire the read after a second grace period. Paho ignores a
		// local net.ErrClosed, but a read timeout retires its pending
		// token, closes the socket and invokes its loss callback once.
		select {
		case <-b.ctx.Done():
			return false
		case <-token.Done():
		case <-time.After(subscriptionTimeout):
			if conn != nil {
				if err := conn.SetReadDeadline(time.Now()); err != nil && b.client.IsConnectionOpen() {
					slog.Warn("MQTT subscription read deadline failed")
				}
			}
			return false
		}
	case <-token.Done():
	}
	if b.ctx.Err() != nil || !b.client.IsConnectionOpen() {
		return false
	}
	sub, ok := token.(*mqtt.SubscribeToken)
	if token.Error() != nil || !ok || len(sub.Result()) != len(b.topics) {
		b.subscriptionFailed(s, "subscribe")
		slog.Warn("MQTT subscription failed")
		return false
	}
	for _, code := range sub.Result() {
		if code == 0x80 {
			b.subscriptionFailed(s, "rejected")
			slog.Warn("MQTT subscription rejected by broker")
			return false
		}
	}
	return true
}

func (b *brokerConnection) subscriptionFailed(s *ConnectionStatus, reason string) {
	if s.State != "subscription_failed" {
		s.SubscriptionFailures++
	}
	now := time.Now()
	if b.unavailable.IsZero() {
		b.unavailable = now
	}
	s.State = "subscription_failed"
	s.LastFailure = reason
	s.LastFailureMS = now.UnixMilli()
	b.report(*s)
}
