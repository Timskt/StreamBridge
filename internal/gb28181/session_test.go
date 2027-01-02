package gb28181

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestPlaybackCloseDuringFinalWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	conn := &rtpTestConn{write: func(data []byte) (int, error) {
		close(started)
		<-ctx.Done() // the peer observed the packet before Write returned
		return len(data), nil
	}}
	call := new(playbackHistory).begin(nil, time.Now())
	call.sdp(true)
	call.ready(true)
	s := &outputSession{ctx: ctx, cancel: cancel, target: new(targetState), playback: call,
		writer: &RTPWriter{tcp: conn, payloadType: 96, ssrc: 1}}
	frame := media.PSFrame{Payload: []byte{1}, Marker: true, Random: true}
	call.beforeWrite(frame, false, 0)
	done := make(chan error, 1)
	go func() { done <- s.writeFrame(frame) }()
	<-started
	s.closeWithReason("peer_closed")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	row := call.snapshot(time.Now(), new(int64))
	if row.VideoFrames != 1 || row.VideoFrames != s.target.videoFrames.Load() || row.Reason != "peer_closed" ||
		row.LastVideoMS == nil || row.ClosedMS == nil || *row.LastVideoMS > *row.ClosedMS {
		t.Fatalf("lost final write during close: %+v", row)
	}
}

func TestMediaDialFailure(t *testing.T) {
	for err, want := range map[error]string{
		syscall.EADDRNOTAVAIL: "tcp_dial_bind", syscall.ENETUNREACH: "tcp_dial_route",
		syscall.EHOSTUNREACH: "tcp_dial_route", syscall.ECONNREFUSED: "tcp_dial_refused",
		context.DeadlineExceeded: "tcp_dial_timeout", syscall.EINVAL: "tcp_dial",
	} {
		if got := dialFailure(&net.OpError{Op: "dial", Err: err}); got != want {
			t.Fatalf("%v became %s, want %s", err, got, want)
		}
	}
}

func TestRTPPortInUseDoesNotBlockAvailablePorts(t *testing.T) {
	busy := listenUDPAt(t, 0)
	defer busy.Close()
	addr := busy.LocalAddr().(*net.UDPAddr)
	a := NewPortAllocator(addr.Port, min(addr.Port+8, 65535))
	conn, err := a.listenRTP(addr.IP)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	bound := conn.LocalAddr().(*net.UDPAddr).Port
	if bound == addr.Port || bound > a.max || len(a.allocated) != 1 {
		t.Fatal("allocator did not release the busy slot or bind another port in range")
	}
	a.Release(bound)
	onlyBusy := NewPortAllocator(addr.Port, addr.Port)
	if _, err := onlyBusy.listenRTP(addr.IP); err == nil || len(onlyBusy.allocated) != 0 {
		t.Fatal("exhausted range must report a bind error and release all slots")
	}
}

func TestOutputSessionMuxesAndSendsPSRTP(t *testing.T) {
	remoteConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer remoteConn.Close()

	fanout := media.NewFanout(4)
	manager := &Manager{cfg: config.SIPConfig{RTPPortMin: 32000, RTPPortMax: 32010}}
	target := &targetState{
		manager: manager,
		cfg:     config.Platform{ID: "target", DeviceID: "device", ChannelID: "channel", Server: "127.0.0.1:5060"},
		fanout:  fanout,
	}
	allocator := NewPortAllocator(32000, 32010)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	offer := Offer{RemoteIP: "127.0.0.1", RemotePort: remoteConn.LocalAddr().(*net.UDPAddr).Port, PayloadType: 96, SSRC: 100000011, SSRCText: "0100000011"}
	session, _, err := newOutputSession(ctx, "call", target, offer, allocator, "127.0.0.1", "127.0.0.1", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()
	go session.run()
	fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Timestamp90k: 90000, Random: true, Marker: true})
	assertPSRTP(t, remoteConn, offer.SSRC)
}

func TestOneRTSPSourceFeedsMultiplePlatformTargets(t *testing.T) {
	remoteA := listenUDPAt(t, freeUDPPort(t))
	defer remoteA.Close()
	remoteB := listenUDPAt(t, freeUDPPort(t))
	defer remoteB.Close()
	fanout := media.NewFanout(4)
	allocator := NewPortAllocator(33000, 33020)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	targetA := &targetState{
		cfg: config.Platform{ID: "platform-a", DeviceID: "device-a", Server: "127.0.0.1:5060"}, fanout: fanout,
	}
	targetB := &targetState{
		cfg: config.Platform{ID: "platform-b", DeviceID: "device-b", Server: "127.0.0.1:5060"}, fanout: fanout,
	}
	offerA := Offer{RemoteIP: "127.0.0.1", RemotePort: remoteA.LocalAddr().(*net.UDPAddr).Port, PayloadType: 96, SSRC: 100000011}
	offerB := Offer{RemoteIP: "127.0.0.1", RemotePort: remoteB.LocalAddr().(*net.UDPAddr).Port, PayloadType: 96, SSRC: 100000012}
	sessionA, _, err := newOutputSession(ctx, "call-a", targetA, offerA, allocator, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessionA.close()
	go sessionA.run()
	sessionB, _, err := newOutputSession(ctx, "call-b", targetB, offerB, allocator, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessionB.close()
	go sessionB.run()

	fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Timestamp90k: 90000, Random: true, Marker: true})
	assertPSRTP(t, remoteA, offerA.SSRC)
	assertPSRTP(t, remoteB, offerB.SSRC)
}

func assertPSRTP(t *testing.T, conn *net.UDPConn, expectedSSRC uint32) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, _, err := conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	var packet rtp.Packet
	if err := packet.Unmarshal(buf[:n]); err != nil {
		t.Fatal(err)
	}
	if packet.PayloadType != 96 || packet.SSRC != expectedSSRC || !packet.Marker {
		t.Fatalf("unexpected RTP header: %+v", packet.Header)
	}
	if len(packet.Payload) < 4 || string(packet.Payload[:4]) != "\x00\x00\x01\xba" {
		t.Fatalf("payload is not MPEG-PS: %x", packet.Payload[:min(8, len(packet.Payload))])
	}
}

func TestOutputSessionStreamModeControlsKeyframeWait(t *testing.T) {
	for _, mode := range []string{"auto", "main"} {
		t.Run(mode, func(t *testing.T) {
			remote := listenUDPAt(t, freeUDPPort(t))
			defer remote.Close()
			fanout := media.NewFanout(4)
			target := &targetState{cfg: config.Platform{ID: mode, DeviceID: mode, StreamMode: mode, Server: "127.0.0.1:5060"}, fanout: fanout}
			allocator := NewPortAllocator(34000, 34010)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			offer := Offer{RemoteIP: "127.0.0.1", RemotePort: remote.LocalAddr().(*net.UDPAddr).Port, PayloadType: 96, SSRC: 1234}
			session, _, err := newOutputSession(ctx, "call", target, offer, allocator, "127.0.0.1", "127.0.0.1", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.close()
			go session.run()
			fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba}, Timestamp90k: 100, Marker: true, Discontinuity: true})
			if mode == "auto" {
				_ = remote.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
				if _, _, err := remote.ReadFromUDP(make([]byte, 256)); err == nil {
					t.Fatal("auto mode forwarded a non-random-access frame")
				}
			}
			fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba}, Timestamp90k: 200, Random: true, Marker: true})
			_ = remote.SetReadDeadline(time.Now().Add(time.Second))
			buf := make([]byte, 256)
			n, _, err := remote.ReadFromUDP(buf)
			if err != nil {
				t.Fatal(err)
			}
			var packet rtp.Packet
			if err := packet.Unmarshal(buf[:n]); err != nil {
				t.Fatal(err)
			}
			wantTimestamp := uint32(200)
			if mode == "main" {
				wantTimestamp = 100
			}
			if packet.Timestamp != wantTimestamp {
				t.Fatalf("got RTP timestamp %d, want %d", packet.Timestamp, wantTimestamp)
			}
		})
	}
}

func TestOutputSessionDropsFrameFlushedAfterDequeue(t *testing.T) {
	remote := listenUDPAt(t, 0)
	defer remote.Close()
	fanout := media.NewFanout(8)
	// Main mode must still recover from a privacy/encoder generation change.
	target := &targetState{cfg: config.Platform{ID: "target", DeviceID: "device", StreamMode: "main"}, fanout: fanout}
	port := freeUDPPort(t)
	allocator := NewPortAllocator(port, min(port+8, 65535))
	offer := Offer{RemoteIP: "127.0.0.1", RemotePort: remote.LocalAddr().(*net.UDPAddr).Port, PayloadType: 96, SSRC: 1234}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	session, _, err := newOutputSession(ctx, "call", target, offer, allocator, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()
	sub := session.currentInput()
	session.playback = new(playbackHistory).begin(target, time.Now())
	session.playback.sdp(false)
	session.playback.ready(false)
	publish := func(pts uint32, value byte, random bool) {
		t.Helper()
		if err := fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, value}, Timestamp90k: pts, Marker: true, Random: random}); err != nil {
			t.Fatal(err)
		}
	}
	publish(90000, 1, true)
	publish(93600, 2, true)
	// Flush the rendition inside the iterator body, after its freshness
	// check and before handing the already-dequeued frame to the writer.
	var sent int
	for frame := range sub.Frames(ctx) {
		if frame.Timestamp90k == 93600 {
			fanout.Flush()
			publish(97200, 3, false)
			publish(100800, 4, true)
			publish(104400, 5, false)
		}
		if err := session.writeInputFrame(sub, frame); err != nil {
			t.Fatal(err)
		}
		if frame.Timestamp90k == 93600 {
			row := session.playback.snapshot(time.Now(), new(int64))
			if row.Stage != "recovering" || row.VideoFrames != 1 || row.Recoveries != 1 {
				t.Fatalf("flush before write hidden until a later frame: %+v", row)
			}
		}
		sent++
		if sent == 5 {
			break
		}
	}
	if sent != 5 {
		t.Fatalf("processed %d frames, want 5", sent)
	}
	if err := remote.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var buf [256]byte
	var seq uint16
	for i, want := range []struct {
		pts   uint32
		value byte
	}{{90000, 1}, {100800, 4}, {104400, 5}} {
		n, _, err := remote.ReadFromUDP(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(buf[:n]); err != nil {
			t.Fatal(err)
		}
		if packet.SSRC != offer.SSRC || i > 0 && packet.SequenceNumber != seq+1 || !packet.Marker ||
			packet.Timestamp != want.pts || !bytes.Equal(packet.Payload, []byte{0, 0, 1, 0xba, want.value}) {
			t.Fatalf("packet %d after sequence %d: header %+v, payload %x", i, seq, packet.Header, packet.Payload)
		}
		seq = packet.SequenceNumber
	}
	if got := target.bytesSent.Load(); got != 15 {
		t.Fatalf("sent %d payload bytes, want three five-byte frames", got)
	}
	row := session.playback.snapshot(time.Now(), new(int64))
	if row.Stage != "streaming" || row.VideoFrames != 3 || row.Recoveries != 1 {
		t.Fatalf("recovery affected call totals: %+v", row)
	}
}
