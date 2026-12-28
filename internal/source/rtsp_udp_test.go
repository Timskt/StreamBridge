package source

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"

	"streambridge/internal/media"
)

// Keep both sockets bound until gortsplib takes ownership of the even/odd pair.
func enableFixtureUDP(t *testing.T, server *gortsplib.Server) {
	t.Helper()
	loopback := net.IPv4(127, 0, 0, 1)
	for range 16 {
		first, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback})
		if err != nil {
			t.Fatal(err)
		}
		port := first.LocalAddr().(*net.UDPAddr).Port
		second, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback, Port: port ^ 1})
		if err != nil {
			first.Close()
			continue
		}
		if port%2 == 1 {
			first, second = second, first
		}
		server.UDPRTPAddress = first.LocalAddr().String()
		server.UDPRTCPAddress = second.LocalAddr().String()
		server.ListenPacket = func(_, address string) (net.PacketConn, error) {
			if address == server.UDPRTPAddress {
				return first, nil
			}
			return second, nil
		}
		return
	}
	t.Fatal("could not bind an RTP/RTCP loopback pair")
}

func TestRTSPSourceUDP(t *testing.T) {
	for _, transport := range []string{"auto", "udp"} {
		t.Run(transport, func(t *testing.T) {
			url, fixture := startRTSPFixture(t, enableFixtureUDP)
			source := &RTSPSource{URL: url, Transport: transport, Fanout: media.NewFanout(4)}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sub := source.Fanout.Subscribe(ctx)
			defer sub.Stop()
			done := make(chan error, 1)
			go func() {
				_, err := source.runOnce(ctx, &sourceClock{}, false, nil)
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("RTSP stopped before PLAY: %v", err)
			case session := <-fixture.sessions:
				if got := session.Transport(); got == nil || got.Protocol != gortsplib.ProtocolUDP {
					t.Fatalf("expected UDP, got %+v", got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for PLAY")
			}
			assertFirstKeyframePS(t, sub)
			cancel()
			<-done
			if fixture.plays.Load() != 1 {
				t.Fatal("expected first keyframe from the original UDP session")
			}
		})
	}
}
