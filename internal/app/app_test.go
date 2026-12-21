package app

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestRunStopsRTSPAndSIPWorkers(t *testing.T) {
	port := freePort(t)
	cfg := &config.Config{
		SIP:      config.SIPConfig{ListenAddress: "127.0.0.1:" + strconv.Itoa(freeUDPPort(t)), AdvertisedIP: "127.0.0.1", RTPListenIP: "127.0.0.1", RTPPortMin: 36000, RTPPortMax: 36010},
		LogLevel: "error",
		Sources: []config.Source{{
			ID: "camera", URL: "rtsp://127.0.0.1:" + strconv.Itoa(port) + "/missing",
			RTSPTransport: "tcp", Reconnect: config.ReconnectConfig{MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond, MinSecs: 1, MaxSecs: 1},
			Targets: []config.Platform{{ID: "target", Server: "127.0.0.1:" + strconv.Itoa(port), ServerID: "server", Domain: "domain", DeviceID: "device", ChannelID: "channel", Username: "auth", Password: "secret", RegisterExpires: 60, KeepaliveSeconds: 5}},
		}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, "test") }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop within the shutdown deadline")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.LocalAddr().(*net.UDPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}
