package source

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// Observe the actual RTP/RTCP probes gortsplib sends before PLAY. Receiving
// a keyframe alone would also pass with a wildcard-bound UDP socket.
type observedUDP struct {
	*net.UDPConn
	peers chan net.Addr
}

func (c *observedUDP) ReadFrom(buf []byte) (int, net.Addr, error) {
	n, peer, err := c.UDPConn.ReadFrom(buf)
	if err == nil {
		select {
		case c.peers <- peer:
		default:
		}
	}
	return n, peer, err
}

func TestRTSPListenIP(t *testing.T) {
	const local = "127.0.0.2"
	probe, err := net.Listen("tcp4", local+":0")
	if err != nil {
		t.Skip("a second loopback IP is required")
	}
	probe.Close()
	for _, tc := range []struct {
		name, transport string
		udp             bool
	}{
		{"tcp", "tcp", false}, {"udp", "udp", true},
		{"auto-udp", "auto", true}, {"auto-tcp", "auto", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rtp, rtcp := make(chan net.Addr, 8), make(chan net.Addr, 8)
			url, fixture := startRTSPFixture(t, func(t *testing.T, server *gortsplib.Server) {
				if !tc.udp {
					return
				}
				enableFixtureUDP(t, server)
				listen := server.ListenPacket
				server.ListenPacket = func(network, address string) (net.PacketConn, error) {
					pc, err := listen(network, address)
					if err != nil {
						return nil, err
					}
					peers := rtp
					if address == server.UDPRTCPAddress {
						peers = rtcp
					}
					return &observedUDP{pc.(*net.UDPConn), peers}, nil
				}
			})
			src := &RTSPSource{URL: url, ListenIP: local, Transport: tc.transport, Fanout: media.NewFanout(8)}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sub := src.Fanout.Subscribe(ctx)
			defer sub.Stop()
			done := make(chan error, 1)
			go func() {
				_, err := src.runOnce(ctx, &sourceClock{}, false, nil)
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("RTSP stopped before PLAY: %v", err)
			case session := <-fixture.sessions:
				conns := session.Conns()
				if len(conns) != 1 || conns[0].NetConn().RemoteAddr().(*net.TCPAddr).IP.String() != local {
					t.Fatal("RTSP control connection used the wrong IP")
				}
				want := gortsplib.ProtocolTCP
				if tc.udp {
					want = gortsplib.ProtocolUDP
				}
				if got := session.Transport(); got == nil || got.Protocol != want {
					t.Fatalf("transport = %+v, want %v", got, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing PLAY")
			}
			if tc.udp {
				for _, peers := range []chan net.Addr{rtp, rtcp} {
					for range 2 { // audio and video
						select {
						case peer := <-peers:
							if peer.(*net.UDPAddr).IP.String() != local {
								t.Fatalf("UDP probe originated from %v", peer)
							}
						case <-time.After(time.Second):
							t.Fatal("missing UDP probe")
						}
					}
				}
			}
			assertFirstKeyframePS(t, sub)
			next := readPSFrame(t, sub)
			if !next.Marker { // Independent UDP audio can arrive before video.
				next = readPSFrame(t, sub)
			}
			if !next.Marker || next.Random || next.Timestamp90k != 3000 {
				t.Fatal("expected a predictive video picture after IDR")
			}
			cancel()
			<-done
		})
	}
}

func TestRTSPListenIPv6(t *testing.T) {
	probe, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("IPv6 loopback unavailable")
	}
	probe.Close()
	url, fixture := startRTSPFixture(t, func(_ *testing.T, server *gortsplib.Server) {
		server.RTSPAddress = "[::1]:0"
	})
	src := &RTSPSource{URL: strings.Replace(url, "127.0.0.1", "[::1]", 1), ListenIP: "::1", Transport: "tcp", Fanout: media.NewFanout(8)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sub := src.Fanout.Subscribe(ctx)
	defer sub.Stop()
	done := make(chan error, 1)
	go func() {
		_, err := src.runOnce(ctx, &sourceClock{}, false, nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("IPv6 RTSP stopped before PLAY: %v", err)
	case session := <-fixture.sessions:
		conns := session.Conns()
		if len(conns) != 1 || conns[0].NetConn().RemoteAddr().(*net.TCPAddr).IP.String() != "::1" {
			t.Fatal("IPv6 control connection used the wrong IP")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing IPv6 PLAY")
	}
	assertFirstKeyframePS(t, sub)
	cancel()
	<-done
}

func TestRTSPListenIPConfig(t *testing.T) {
	cfg, err := config.Parse([]byte(`sources:
  - id: camera
    url: rtsp://127.0.0.1/stream
    rtsp_listen_ip: 127.0.0.2
    rtsp_outputs:
      - publish_url: rtsp://127.0.0.1/relay
`))
	if err != nil {
		t.Fatal(err)
	}
	s := &cfg.Sources[0]
	if s.RTSPListenIP != "127.0.0.2" || cfg.Validate() != nil {
		t.Fatalf("configured source: %v", cfg.Validate())
	}
	for _, ip := range []string{"hostname", "127.0.0.1:3000", "0.0.0.0", "::", "::1", "239.1.2.3", "255.255.255.255"} {
		s.RTSPListenIP = ip
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "rtsp_listen_ip") {
			t.Errorf("expected binding validation error for %q, got %v", ip, err)
		}
	}
	s.RTSPListenIP, s.URL = "::1", "rtsp://[::1]/live"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s.BackupURL = "rtsp://127.0.0.1/backup"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "rtsp_listen_ip") {
		t.Fatalf("backup address family validation failed: %v", err)
	}
	s.RTSPListenIP = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default route should allow mixed address families: %v", err)
	}
}
