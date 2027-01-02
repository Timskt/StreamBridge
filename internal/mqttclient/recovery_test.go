//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/config"
)

func TestMQTTRecoveryCloseDuringBackoff(t *testing.T) {
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	client, err := Start(t.Context(), config.MQTTConfig{
		Broker: "tcp://" + broker.Addr().String(), ClientID: "send-only", PublishOnly: true,
		WorkflowPublish: []config.MQTTDestination{{ID: "ops", Topic: "outgoing/ops"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for round := range 2 {
		if err := broker.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		conn, err := broker.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		packet, err := packets.ReadPacket(conn)
		if _, ok := packet.(*packets.ConnectPacket); err != nil || !ok {
			t.Fatal("expected CONNECT")
		}
		if err := packets.NewControlPacket(packets.Connack).Write(conn); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for client.ConnectionStatus().State != "ready" {
			if time.Now().After(deadline) {
				t.Fatal("not connected")
			}
			time.Sleep(time.Millisecond)
		}
		status := client.ConnectionStatus()
		if !status.PublishOnly || status.Reconnects != uint64(round) || client.publisher.generation.Load() != uint64(round) {
			t.Fatal("publish-only transport and generation disagree", status)
		}
		notice := WorkflowNotice{PublishCommand: PublishCommand{Client: "send-only", Destination: "ops", Level: "info"}, Graph: "alarm", Node: "notify", Origin: "manual"}
		if _, err := client.PublishWorkflow(notice); err != nil {
			t.Fatal(err)
		}
		packet, err = packets.ReadPacket(conn)
		if _, ok := packet.(*packets.PublishPacket); err != nil || !ok {
			t.Fatal("publish-only client did not deliver after CONNACK")
		}
		conn.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for client.ConnectionStatus().State != "backoff" {
		if time.Now().After(deadline) {
			t.Fatal("second loss did not enter backoff")
		}
		time.Sleep(time.Millisecond)
	}
	client.Close()
	if got := client.ConnectionStatus(); got.State != "stopped" || got.NextRetryMS != 0 || got.Disconnects != 2 {
		t.Fatal("shutdown retained a pending reconnect", got)
	}
	if err := broker.SetDeadline(time.Now().Add(1300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := broker.AcceptTCP(); err == nil {
		conn.Close()
		t.Fatal("broker received a new connection after Close")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestMQTTRecoveryCancelHandshake(t *testing.T) {
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	client, err := Start(t.Context(), config.MQTTConfig{
		Broker: "tcp://" + broker.Addr().String(), ClientID: "probe",
	}, func(string, string, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := broker.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := broker.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := packets.ReadPacket(conn); err != nil {
		t.Fatal(err)
	}
	client.Close()
	// Another dial for the MQTT 3.1 fallback must not outlive cancellation.
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatal("CONNACK wait retained socket", err)
	}
	if err := broker.SetDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if extra, err := broker.AcceptTCP(); err == nil {
		extra.Close()
		t.Fatal("MQTT fallback redialed after shutdown")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	// A newly started client may still use the 3.1 compatibility path.
	restarted, err := Start(t.Context(), config.MQTTConfig{
		Broker: "tcp://" + broker.Addr().String(), ClientID: "probe",
	}, func(string, string, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := broker.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, version := range []byte{4, 3} {
		conn, err := broker.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		pkt, err := packets.ReadPacket(conn)
		if req, ok := pkt.(*packets.ConnectPacket); err != nil || !ok || req.ProtocolVersion != version {
			t.Fatal("missing protocol fallback")
		}
		ack := packets.NewControlPacket(packets.Connack).(*packets.ConnackPacket)
		if version == 4 {
			ack.ReturnCode = packets.ErrRefusedBadProtocolVersion
		}
		if err := ack.Write(conn); err != nil {
			t.Fatal(err)
		}
		if version == 3 {
			pkt, err = packets.ReadPacket(conn)
			if _, ok := pkt.(*packets.SubscribePacket); err != nil || !ok {
				t.Fatal("subscription missing after restart")
			}
			restarted.Close()
			if n, err := io.Copy(io.Discard, io.LimitReader(conn, 3)); err != nil || n > 2 {
				t.Fatal("socket not released while awaiting SUBACK")
			}
		}
	}
}

// Only the dial and wall clock are simulated. Paho still sends and parses
// the MQTT packets, dispatches callbacks and drains the subscription tokens.
type recoveryBroker struct {
	client  Client
	cancel  context.CancelFunc
	offline atomic.Bool
	dials   atomic.Int32
	opened  chan net.Conn
	peer    net.Conn
}

// Match a TCP socket closed by the local client. net.Pipe otherwise
// reports io.ErrClosedPipe, which Paho treats as a remote disconnect.
type recoverySocket struct{ net.Conn }

func (c recoverySocket) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.ErrClosedPipe) {
		return n, net.ErrClosed
	}
	return n, err
}

func startRecoveryBroker(t *testing.T, offline bool) *recoveryBroker {
	ctx, cancel := context.WithCancel(t.Context())
	b := &recoveryBroker{cancel: cancel, opened: make(chan net.Conn, 1)}
	b.offline.Store(offline)
	b.client.broker.topics = map[string]byte{"one": 0, "two": 0}
	options := mqtt.NewClientOptions().AddBroker("tcp://127.0.0.1").SetClientID("loop").SetKeepAlive(0).
		SetConnectTimeout(5 * time.Second).SetWriteTimeout(time.Second).
		SetCustomOpenConnectionFn(func(*url.URL, mqtt.ClientOptions) (net.Conn, error) {
			b.dials.Add(1)
			if b.offline.Load() {
				return nil, errors.New("offline")
			}
			local, remote := net.Pipe()
			b.opened <- remote
			return b.client.broker.trackHandshake(ctx, recoverySocket{local})
		})
	b.client.startBroker(ctx, options)
	synctest.Wait()
	return b
}

func (b *recoveryBroker) close() {
	b.cancel()
	if b.peer != nil {
		b.peer.Close()
	}
	b.client.broker.close()
	synctest.Wait()
}

func (b *recoveryBroker) connect(t *testing.T) *packets.SubackPacket {
	t.Helper()
	synctest.Wait()
	select {
	case b.peer = <-b.opened:
	default:
		t.Fatal("missing transport")
	}
	packet, err := packets.ReadPacket(b.peer)
	if _, ok := packet.(*packets.ConnectPacket); err != nil || !ok {
		t.Fatal("expected CONNECT", err)
	}
	if err := packets.NewControlPacket(packets.Connack).Write(b.peer); err != nil {
		t.Fatal(err)
	}
	packet, err = packets.ReadPacket(b.peer)
	sub, ok := packet.(*packets.SubscribePacket)
	if err != nil || !ok || len(sub.Topics) != 2 {
		t.Fatal("missing SUBSCRIBE", err)
	}
	ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
	ack.MessageID, ack.ReturnCodes = sub.MessageID, []byte{0, 0}
	return ack
}

func (b *recoveryBroker) ack(t *testing.T, ack *packets.SubackPacket) ConnectionStatus {
	t.Helper()
	if err := ack.Write(b.peer); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	return b.client.ConnectionStatus()
}

func (b *recoveryBroker) wait(t *testing.T, seconds int) {
	t.Helper()
	synctest.Wait()
	if seconds == 0 {
		return
	}
	s := b.client.ConnectionStatus()
	wait := time.Duration(seconds) * time.Second
	if s.State != "backoff" || s.NextRetryMS != time.Now().Add(wait).UnixMilli() {
		t.Fatal("incorrect retry deadline", seconds, s)
	}
	dials := b.dials.Load()
	time.Sleep(wait - time.Millisecond)
	synctest.Wait()
	if b.dials.Load() != dials {
		t.Fatal("dial before deadline")
	}
	time.Sleep(time.Millisecond)
	synctest.Wait()
	if b.dials.Load() != dials+1 {
		t.Fatal("expected exactly one retry")
	}
}

func TestMQTTRecoveryInitialAndRepeatedFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := startRecoveryBroker(t, true)
		defer b.close()
		b.wait(t, 5)
		b.offline.Store(false)
		b.wait(t, 5)
		s := b.ack(t, b.connect(t))
		if s.State != "ready" || s.Attempts != 3 || s.ConnectFailures != 2 || s.Reconnects != 0 || s.Disconnects != 0 || s.RecoveryDurationMS != 10000 {
			t.Fatal("initial retry did not recover", s)
		}
		for i, seconds := range []int{0, 1, 2, 4, 8, 10, 10, 10} {
			b.peer.Close()
			b.wait(t, seconds)
			s = b.ack(t, b.connect(t))
			if s.State != "ready" || s.Disconnects != uint64(i+1) || s.Reconnects != s.Disconnects || s.RecoveryDurationMS != int64(seconds)*1000 || s.NextRetryMS != 0 {
				t.Fatal("wrong loss recovery", i, s)
			}
		}
		b.offline.Store(true)
		b.peer.Close()
		b.wait(t, 10)
		for _, seconds := range []int{1, 2, 4, 8, 10, 10} {
			b.wait(t, seconds)
		}
		b.offline.Store(false)
		b.wait(t, 10)
		s = b.ack(t, b.connect(t))
		if s.State != "ready" || s.LastFailure != "connect" || s.ConnectFailures != 9 || s.Disconnects != 9 || s.Reconnects != 9 || s.RecoveryDurationMS != 55000 {
			t.Fatal("backoff windows not independent", s)
		}
		time.Sleep(7 * time.Second)
		b.peer.Close()
		s = b.ack(t, b.connect(t))
		if s.State != "ready" || s.RecoveryDurationMS != 0 || s.Reconnects != 10 || s.LastRecoveredMS != time.Now().UnixMilli() {
			t.Fatal("healthy interval failed to reset loss delay", s)
		}
	})
}

func TestMQTTRecoverySubscriptionAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := startRecoveryBroker(t, false)
		defer b.close()
		ack := b.connect(t)
		if s := b.client.ConnectionStatus(); s.State != "subscribing" {
			t.Fatal("reported ready before SUBACK", s)
		}
		ack.ReturnCodes[1] = 0x80
		if s := b.ack(t, ack); s.State != "subscription_failed" || s.LastFailure != "rejected" || s.SubscriptionFailures != 1 {
			t.Fatal("partial denial hidden", s)
		}
		b.peer.Close()
		ack = b.connect(t)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if s := b.client.ConnectionStatus(); s.State != "subscription_failed" || s.LastFailure != "timeout" || s.SubscriptionFailures != 2 || s.LastRecoveredMS != 0 {
			t.Fatal("missing timeout", s)
		}
		if s := b.ack(t, ack); s.State != "ready" || s.RecoveryDurationMS != 6000 || s.SubscriptionFailures != 2 {
			t.Fatal("late SUBACK did not restore readiness", s)
		}
		b.peer.Close()
		b.wait(t, 1)
		b.connect(t)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		b.peer.Close()
		b.wait(t, 2)
		b.connect(t)
		b.close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if s := b.client.ConnectionStatus(); s.State != "stopped" || s.SubscriptionFailures != 3 || b.dials.Load() != 4 {
			t.Fatal("subscription continued after shutdown", s, b.dials.Load())
		}
	})
}

func TestMQTTRecoveryCancelInitialWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := startRecoveryBroker(t, true)
		b.close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if s := b.client.ConnectionStatus(); s.State != "stopped" || s.NextRetryMS != 0 || b.dials.Load() != 1 {
			t.Fatal("initial retry survived shutdown", s, b.dials.Load())
		}
	})
}

func TestMQTTRecoveryMissingSubscriptionConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := startRecoveryBroker(t, false)
		defer b.close()
		b.connect(t)
		// Keep the socket open, but never acknowledge this subscription.
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if b.dials.Load() != 2 {
			t.Fatalf("lost SUBACK stranded the subscriber: %+v", b.client.ConnectionStatus())
		}
		if _, err := b.peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("unconfirmed socket was not retired: %v", err)
		}
		b.peer.Close()
		s := b.ack(t, b.connect(t))
		if s.State != "ready" || s.Disconnects != 1 || s.Reconnects != 1 || s.LastFailure != "timeout" || s.SubscriptionFailures != 1 {
			t.Fatalf("subscription did not recover exactly once: %+v", s)
		}
	})
}

func BenchmarkMQTTConnectionStatus(b *testing.B) {
	client := &Client{}
	client.broker.status = ConnectionStatus{State: "ready", Attempts: 1}
	b.ReportAllocs()
	for b.Loop() {
		client.ConnectionStatus()
	}
	b.ReportMetric(float64(reflect.TypeFor[brokerConnection]().Size()), "B/client")
}
