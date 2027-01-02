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
	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func TestRebindAdvancesBothProgramAndRTPClocks(t *testing.T) {
	const wrap = int64(1 << 32)
	for _, tc := range []struct {
		name            string
		old, next, step int64
	}{
		{"same millisecond", 611910, 611921, 90},
		{"after RTP wrap", wrap + 90000, 0, 90},
		{"independent clock", 90000, wrap + 93600, 3600},
		{"through RTP wrap", wrap - 1800, wrap + 1800, 3600},
		{"through PS wrap", 2*wrap - 1800, 2*wrap + 1800, 3600},
		{"new encoder after twelve hours", 12 * 3600 * 90000, 0, 90},
		{"older encoder ahead by two hours", 90000, (2*3600 + 1) * 90000, 90},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := media.NewFanout(2), media.NewFanout(2)
			r := startPipeReceiver(t, old, "rebind-clock")
			var sequence uint16
			check := func(fanout *media.Fanout, start, offset int64, units ...media.AccessUnit) {
				t.Helper()
				mux, err := media.NewProgramMuxer(media.CodecH264, media.CodecG711A)
				if err != nil {
					t.Fatal(err)
				}
				for i, unit := range units {
					pts := start + int64(i)*1800
					unit.PTS90k, unit.DTS90k = pts, pts
					if err := mux.MuxAndPublish(unit, fanout); err != nil {
						t.Fatal(err)
					}
					packet := readPlaybackPacket(t, r.stream, true)
					if packet.SequenceNumber != sequence || packet.Marker != unit.IsVideo() || packet.Timestamp != uint32(pts+offset) {
						t.Fatalf("unexpected RTP header at %d: %v", sequence, packet.Header)
					}
					// ProgramMuxer quantizes before the per-dialog adjustment.
					const mask = 1<<33 - 1
					wantSCR := uint64(pts/90*90+offset) & mask
					var pack mpeg2.PSPackHeader
					if err := pack.Decode(codec.NewBitStream(packet.Payload)); err != nil || pack.System_clock_reference_base != wantSCR {
						t.Fatalf("packet %d SCR %d, want %d: %v", sequence, pack.System_clock_reference_base, wantSCR, err)
					}
					stream := byte(0xe0)
					if unit.IsAudio() {
						stream = 0xc0
					}
					pos := bytes.Index(packet.Payload, []byte{0, 0, 1, stream})
					if pos < 0 {
						t.Fatalf("missing PES at %d", sequence)
					}
					var pes mpeg2.PesPacket
					wantDTS := (wantSCR + 3600) & mask
					if err := pes.Decode(codec.NewBitStream(packet.Payload[pos:])); err != nil || pes.Pts != wantDTS || pes.Dts != wantDTS {
						t.Fatalf("packet %d PTS/DTS %d/%d, want %d: %v", sequence, pes.Pts, pes.Dts, wantDTS, err)
					}
					sequence++
				}
			}
			idr := media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{0x65, 0x42}}}
			audio := media.AccessUnit{Codec: media.CodecG711A, Payload: make([]byte, 160)}
			predicted := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 0x44}}}
			check(old, tc.old, 0, idr)
			if !r.session.replaceInput(next, status.PlaybackRoute{}) || old.Active() {
				t.Fatal("failed to transfer subscription")
			}
			check(next, tc.next, tc.old+tc.step-tc.next, idr, audio, predicted)
			if !r.session.replaceInput(old, status.PlaybackRoute{}) || next.Active() {
				t.Fatal("failed to return to the original subscription")
			}
			check(old, tc.old+tc.step+5400, 0, idr, audio, predicted)
			r.session.close()
			<-r.done
		})
	}
}

func TestRebindKeepsElapsedVideoPause(t *testing.T) {
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	const afterPause = 3 * 90000
	units, err := mux.Mux(media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{0x65, 0x41}},
		PTS90k: afterPause, DTS90k: afterPause})
	if err != nil || len(units) != 1 {
		t.Fatalf("mux: %v", err)
	}
	s := outputSession{clockStarted: true, hasProgramClock: true, lastMediaTime: 90000}
	s.lastVideo.Store(time.Now().Add(-2 * time.Second))
	if offset, latest, known := s.inputClock(&units[0]); !known || offset != 0 || latest != afterPause {
		t.Fatalf("legitimate pause lost: offset %d, clock %d, known %t", offset, latest, known)
	}
}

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
