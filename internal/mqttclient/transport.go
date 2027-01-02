//go:build !lite && !liteweb

package mqttclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"os"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"golang.org/x/net/proxy"
)

// Paho can dial twice within a single Connect call when negotiating MQTT
// 3.1.1 / 3.1. Guard each dial and keep the current socket until CONNACK so
// cancellation can interrupt the handshake before Paho owns the session.
func (b *brokerConnection) open(broker *url.URL, options mqtt.ClientOptions) (net.Conn, error) {
	if err := b.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(b.ctx, options.ConnectTimeout)
	defer cancel()
	conn, err := dialBroker(ctx, broker, options)
	if err != nil {
		return nil, err
	}
	return b.trackHandshake(ctx, conn)
}

func (b *brokerConnection) trackHandshake(ctx context.Context, conn net.Conn) (net.Conn, error) {
	b.mu.Lock()
	err := ctx.Err()
	if err == nil {
		b.handshake = conn
	}
	b.mu.Unlock()
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func dialBroker(ctx context.Context, broker *url.URL, options mqtt.ClientOptions) (net.Conn, error) {
	switch broker.Scheme {
	case "ws", "wss":
		return mqtt.NewWebsocket(broker.String(), options.TLSConfig, options.ConnectTimeout, options.HTTPHeaders, options.WebsocketOptions)
	case "mqtt", "tcp", "mqtts", "ssl":
	default:
		return nil, errors.New("invalid broker transport")
	}
	secure := broker.Scheme == "mqtts" || broker.Scheme == "ssl"
	// Match Paho's proxy selection. TLS uses a direct route unless the
	// lower-case all_proxy is set. Both paths retain the dial timeout.
	var dialer proxy.ContextDialer = options.Dialer
	if !secure || os.Getenv("all_proxy") != "" {
		var ok bool
		dialer, ok = proxy.FromEnvironmentUsing(options.Dialer).(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("broker proxy does not support cancellation")
		}
	}
	conn, err := dialer.DialContext(ctx, "tcp", broker.Host)
	if err != nil || !secure {
		return conn, err
	}
	cfg := &tls.Config{}
	if options.TLSConfig != nil {
		cfg = options.TLSConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName = broker.Hostname()
	}
	secured := tls.Client(conn, cfg)
	if err := secured.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	return secured, nil
}
