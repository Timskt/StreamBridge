//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/config"
)

type workflowTestToken struct {
	mqtt.Token
	done chan struct{}
}

func (t *workflowTestToken) Done() <-chan struct{} { return t.done }
func (*workflowTestToken) Error() error            { return nil }

type workflowTestTransport struct {
	mqtt.Client
	open    atomic.Bool
	writes  atomic.Int32
	started chan struct{}
	token   *workflowTestToken
}

func (p *workflowTestTransport) IsConnectionOpen() bool { return p.open.Load() }
func (p *workflowTestTransport) Publish(string, byte, bool, any) mqtt.Token {
	if p.writes.Add(1) == 1 {
		close(p.started)
	}
	return p.token
}

func TestWorkflowPublisherAdmissionTimeoutAndShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport := &workflowTestTransport{started: make(chan struct{}), token: &workflowTestToken{done: make(chan struct{})}}
	cfg := config.MQTTConfig{ClientID: "edge", WorkflowPublish: []config.MQTTDestination{{ID: "ops", Topic: "outgoing/ops"}}}
	options := mqtt.NewClientOptions()
	p := newWorkflowPublisher(ctx, cfg, options)
	p.client = transport
	c := &Client{publisher: p}
	n := WorkflowNotice{PublishCommand: PublishCommand{Client: "edge", Destination: "ops", Level: "warning"}, Graph: "alarm", Revision: 1, Node: "notify", Origin: "http"}
	if receipt, err := c.PublishWorkflow(n); receipt != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatal("offline enqueue accepted")
	}
	transport.open.Store(true)
	for _, bad := range []PublishCommand{
		{Client: "other", Destination: "ops", Level: "warning"},
		{Client: "edge", Destination: "unconfigured", Level: "warning"},
		{Client: "edge", Destination: "ops", Level: "unknown"},
	} {
		invalid := n
		invalid.PublishCommand = bad
		if _, err := c.PublishWorkflow(invalid); !errors.Is(err, ErrUnavailable) {
			t.Fatal("invalid route accepted")
		}
	}
	if result := p.publish(publishRequest{notice: n, queued: time.Now().Add(-2 * workflowQueueTTL)}); result != "expired" {
		t.Fatal(result)
	}
	options.OnReconnecting(transport, options)
	if result := p.publish(publishRequest{notice: n, queued: time.Now()}); result != "disconnected" || transport.writes.Load() != 0 {
		t.Fatal("stale send after reconnect", result)
	}
	go p.run()
	first, err := c.PublishWorkflow(n)
	if first == "" || err != nil {
		t.Fatal(err)
	}
	select {
	case <-transport.started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	for range cap(p.queue) {
		if _, err := c.PublishWorkflow(n); err != nil {
			t.Fatal(err)
		}
	}
	if receipt, err := c.PublishWorkflow(n); receipt != "" || !errors.Is(err, ErrQueueFull) {
		t.Fatal("queue overflow reported success")
	}
	if len(c.WorkflowDeliveries()) != cap(p.queue)+1 {
		t.Fatal("admission count mismatch")
	}
	cancel()
	select {
	case <-p.done:
	case <-time.After(time.Second):
		t.Fatal("worker blocked on delivery token")
	}
	recent := c.WorkflowDeliveries()
	for _, result := range recent {
		expected := "canceled"
		if result.Receipt == first {
			expected = "unknown"
		}
		if result.FinishedMS == 0 || result.Outcome != expected {
			t.Fatal("pending receipt after shutdown", result.Outcome)
		}
	}
	if transport.writes.Load() != 1 || len(p.queue) != 0 {
		t.Fatal("replayed or retained pending notices")
	}
	if _, err := c.PublishWorkflow(n); !errors.Is(err, ErrUnavailable) {
		t.Fatal("accepted after cancellation")
	}
}

func TestWorkflowPublisherBoundedReceipts(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport := &workflowTestTransport{started: make(chan struct{}), token: &workflowTestToken{done: make(chan struct{})}}
	transport.open.Store(true)
	cfg := config.MQTTConfig{ClientID: "edge", WorkflowPublish: []config.MQTTDestination{{ID: "ops", Topic: "outgoing/ops"}}}
	p := newWorkflowPublisher(ctx, cfg, mqtt.NewClientOptions())
	p.client = transport
	c := &Client{publisher: p}
	n := WorkflowNotice{PublishCommand: PublishCommand{Client: "edge", Destination: "ops", Level: "warning"}, Graph: "alarm", Revision: 1, Node: "notify", Origin: "http"}
	if got := p.publish(publishRequest{notice: n, queued: time.Now()}); got != "unknown" {
		t.Fatal("missing timeout", got)
	}
	close(transport.token.done)
	var last string
	for range 2*len(p.recent) + 1 {
		receipt, err := c.PublishWorkflow(n)
		if err != nil {
			t.Fatal(err)
		}
		req := <-p.queue
		p.finish(req, p.publish(req))
		last = receipt
	}
	if recent := c.WorkflowDeliveries(); len(recent) != len(p.recent) || recent[0].Receipt != last || recent[0].Outcome != "written" {
		t.Fatal("unbounded or stale receipts")
	}
}

func TestWorkflowPublisherOnlyHasNoSubscriptions(t *testing.T) {
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	if err := broker.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client, err := Start(t.Context(), config.MQTTConfig{
		Broker: "tcp://" + broker.Addr().String(), ClientID: "send-only", PublishOnly: true,
		WorkflowPublish: []config.MQTTDestination{{ID: "ops", Topic: "outgoing/ops"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := broker.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	connect, err := packets.ReadPacket(conn)
	if _, ok := connect.(*packets.ConnectPacket); err != nil || !ok {
		t.Fatal("expected CONNECT", err)
	}
	if err := packets.NewControlPacket(packets.Connack).Write(conn); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !client.publisher.client.IsConnectionOpen() {
		if time.Now().After(deadline) {
			t.Fatal("broker connection didn't become ready")
		}
		time.Sleep(time.Millisecond)
	}
	notice := WorkflowNotice{PublishCommand: PublishCommand{Client: "send-only", Destination: "ops", Level: "info"}, Graph: "status", Node: "notice", Origin: "calendar_interval"}
	receipt, err := client.PublishWorkflow(notice)
	if err != nil {
		t.Fatal(err)
	}
	packet, err := packets.ReadPacket(conn)
	if err != nil {
		t.Fatal(err)
	}
	message, ok := packet.(*packets.PublishPacket)
	if !ok || message.TopicName != "outgoing/ops" {
		t.Fatal("publish-only MQTT session subscribed or sent to an unexpected topic")
	}
	var body struct {
		Workflow WorkflowNotice `json:"workflow"`
	}
	notice.Receipt = receipt
	if err := json.Unmarshal(message.Payload, &body); err != nil || body.Workflow != notice {
		t.Fatalf("scheduled MQTT notice did not round-trip: %+v, %v", body.Workflow, err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err = packets.ReadPacket(conn)
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal("publish-only MQTT session sent another packet")
	}
}
