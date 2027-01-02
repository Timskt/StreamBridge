//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"
	"golang.org/x/net/websocket"
)

func TestMQTTRecoveryCancelDial(t *testing.T) {
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	started, stopped := make(chan struct{}), make(chan error, 1)
	options := mqtt.NewClientOptions().AddBroker("tcp://" + broker.Addr().String()).SetConnectTimeout(5 * time.Second)
	// net.Dialer calls this hook after creating the socket, before connect.
	options.Dialer.ControlContext = func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
		close(started)
		<-ctx.Done()
		stopped <- ctx.Err()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &Client{}
	c.startBroker(ctx, options)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("dial did not reach TCP control hook")
	}
	cancel()
	c.broker.close()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("dial reached timeout instead of cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("dial survived cancellation")
	}
	if s := c.ConnectionStatus(); s.State != "stopped" || s.Attempts != 1 || s.NextRetryMS != 0 {
		t.Fatal("unexpected retry during cancelled dial", s)
	}
}

func TestMQTTRecoveryTLSAndWebSocket(t *testing.T) {
	// Exercise the real websocket subprotocol, path, query and payload.
	server := websocket.Server{
		Handshake: func(cfg *websocket.Config, r *http.Request) error {
			if r.URL.EscapedPath() != "/ingress/mqtt" || r.URL.RawQuery != "mode=fake" || len(cfg.Protocol) != 1 || cfg.Protocol[0] != "mqtt" {
				return errors.New("unexpected websocket route")
			}
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			defer conn.Close()
			conn.PayloadType = websocket.BinaryFrame
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if packet, err := packets.ReadPacket(conn); err == nil {
				if _, ok := packet.(*packets.ConnectPacket); ok {
					packets.NewControlPacket(packets.Connack).Write(conn)
				}
			}
		},
	}
	plain := httptest.NewServer(server)
	defer plain.Close()
	secure := httptest.NewUnstartedServer(server)
	secure.Config.ErrorLog = log.New(io.Discard, "", 0)
	secure.StartTLS()
	defer secure.Close()
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	for _, scheme := range []string{"mqtts", "ssl", "ws", "wss"} {
		t.Run(scheme, func(t *testing.T) {
			peer := secure.Listener.Addr().String()
			if scheme == "ws" {
				peer = plain.Listener.Addr().String()
			}
			address := &url.URL{Scheme: scheme, Host: peer, Path: "/ingress/mqtt", RawQuery: "mode=fake"}
			options := mqtt.NewClientOptions().SetConnectTimeout(3 * time.Second).SetTLSConfig(&tls.Config{RootCAs: roots})
			b := brokerConnection{ctx: t.Context()}
			conn, err := b.open(address, *options)
			if err != nil {
				t.Fatal("broker transport failed")
			}
			defer conn.Close()
			if options.TLSConfig.ServerName != "" {
				t.Fatal("shared TLS settings mutated")
			}
			if scheme == "ws" || scheme == "wss" {
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				request := packets.NewControlPacket(packets.Connect).(*packets.ConnectPacket)
				request.ProtocolName, request.ProtocolVersion, request.ClientIdentifier, request.CleanSession = "MQTT", 4, "loop", true
				if err := request.Write(conn); err != nil {
					t.Fatal("websocket MQTT write failed")
				}
				pkt, err := packets.ReadPacket(conn)
				if _, ok := pkt.(*packets.ConnackPacket); err != nil || !ok {
					t.Fatal("websocket MQTT read failed")
				}
			}
			if scheme != "ws" {
				for _, cfg := range []*tls.Config{{RootCAs: roots, ServerName: "invalid.invalid"}, nil} {
					options.SetTLSConfig(cfg)
					if untrusted, err := b.open(address, *options); err == nil {
						untrusted.Close()
						t.Fatal("untrusted peer accepted")
					}
				}
			}
		})
	}
}

func TestMQTTRecoveryProxy(t *testing.T) {
	// x/net/proxy caches the environment on first use. Isolate the local
	// SOCKS5 test from other MQTT tests and from the host environment.
	if os.Getenv("STREAMBRIDGE_TEST_MQTT_PROXY_CHILD") == "1" {
		options := mqtt.NewClientOptions().SetConnectTimeout(3 * time.Second)
		b := brokerConnection{ctx: t.Context()}
		conn, err := b.open(&url.URL{Scheme: "mqtt", Host: "127.0.0.1:1"}, *options)
		if err != nil {
			t.Fatal("proxy connection failed")
		}
		conn.Close()
		return
	}
	server, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMQTTRecoveryProxy$")
	cmd.Env = []string{"ALL_PROXY=socks5://" + server.Addr().String(), "STREAMBRIDGE_TEST_MQTT_PROXY_CHILD=1"}
	if err := cmd.Start(); err != nil {
		t.Fatal("could not start proxy fixture")
	}
	defer func() {
		if err := cmd.Wait(); err != nil {
			t.Error("proxy connection failed")
		}
	}()
	if err := server.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := server.AcceptTCP()
	if err != nil {
		t.Fatal("missing proxy connection")
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, exchange := range []struct{ want, send string }{
		{"\x05\x01\x00", "\x05\x00"},
		{"\x05\x01\x00\x01\x7f\x00\x00\x01\x00\x01", "\x05\x00\x00\x01\x7f\x00\x00\x01\x00\x01"},
	} {
		request := make([]byte, len(exchange.want))
		if _, err := io.ReadFull(conn, request); err != nil || string(request) != exchange.want {
			t.Fatal("invalid SOCKS5 request")
		}
		if _, err := io.WriteString(conn, exchange.send); err != nil {
			t.Fatal("proxy response failed")
		}
	}
}
