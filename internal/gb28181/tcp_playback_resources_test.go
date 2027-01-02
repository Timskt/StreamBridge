package gb28181

import (
	"bytes"
	"flag"
	"io"
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

var tcpPlaybackPeers = flag.Int("tcp-playback-peers", 0, "sample retained resources with 2–512 concurrent loopback GB TCP sessions")

func sampleTCPPlayback(t *testing.T, phase string) (uint64, int) {
	// Only force GC and compare process-wide counters in an isolated run.
	if *tcpPlaybackPeers == 0 {
		return 0, 0
	}
	runtime.GC()
	runtime.GC() // drop the previous generation of pooled write buffers
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	rss, handles := playbackProcessCounters()
	workers := runtime.NumGoroutine()
	t.Logf("%s: heap=%d bytes, runtime=%d KiB, rss=%d KiB, handles=%d, goroutines=%d",
		phase, stats.HeapAlloc, stats.Sys/1024, rss/1024, handles, workers)
	return handles, workers
}

// Four pending writes hold the same out-of-pool IDR. Use net.Pipe to
// prevent kernel buffering from hiding a per-writer copy of the frame.
func TestBlockedTCPClockShiftResources(t *testing.T) {
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	old, shared := media.NewFanout(1), media.NewFanout(1)
	var peers [4]*pipeReceiver
	for i := range peers {
		peers[i] = startPipeHistoryReceiver(t, old, strconv.Itoa(i), new(playbackHistory), 4*time.Second)
	}
	prior := media.PSFrame{Timestamp90k: 90000, DecodeTime90k: 90000, Payload: []byte{1}, Marker: true, Random: true}
	if err := old.Publish(prior); err != nil {
		t.Fatal(err)
	}
	for _, peer := range peers {
		peer.expectFrame(t, prior)
		if !peer.session.replaceInput(shared, status.PlaybackRoute{}) {
			t.Fatal("failed to rebind TCP session")
		}
	}
	sampleTCPPlayback(t, "ready")
	nalu := bytes.Repeat([]byte{0x65}, 768<<10)
	if err := mux.MuxAndPublish(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, Random: true}, shared); err != nil {
		t.Fatal(err)
	}
	for _, peer := range peers {
		if _, err := peer.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
	}
	sampleTCPPlayback(t, "blocked")
	for _, peer := range peers {
		peer.session.close()
		<-peer.done
	}
	sampleTCPPlayback(t, "released")
	if old.Active() || shared.Active() || shared.PSQueueStats().QueuedFrames != 0 {
		t.Fatal("blocked writes retained media subscriptions")
	}
}

// The TCP connections remain open between frames, with each sender's
// peer-closure reader waiting for more input. This isolates concurrent media
// costs from SIP retransmission timers and excludes decoder processes.
func TestConcurrentTCPPlaybackResources(t *testing.T) {
	count := *tcpPlaybackPeers
	if count == 0 {
		count = 4
	}
	if count < 2 || count > 512 {
		t.Fatal("tcp-playback-peers must be between 2 and 512")
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	deadline := time.Now().Add(10 * time.Second)
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	type peer struct {
		conn    *net.TCPConn
		session *outputSession
		done    chan struct{}
	}
	peers := make([]peer, count)
	defer func() {
		for _, peer := range peers {
			if peer.conn != nil {
				peer.conn.Close()
			}
		}
	}()
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: len(peers)})
	target := &targetState{cfg: config.Platform{StreamMode: "main"}, fanout: fanout}
	offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: listener.Addr().(*net.TCPAddr).Port, PayloadType: 96}
	acked := make(chan struct{})
	close(acked)
	initialHandles, initialWorkers := sampleTCPPlayback(t, "initial")
	for i := range peers {
		session, _, err := newOutputSession(t.Context(), strconv.Itoa(i), target, offer, nil, "127.0.0.1", "127.0.0.1", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			session.runTCP(acked, "127.0.0.1")
		}()
		conn, err := listener.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		peers[i] = peer{conn: conn, session: session, done: done}
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}

	for seq := range 2 {
		// A receiver may send traffic on the socket. Draining it must not
		// stop forward media or make the following FIN go unnoticed.
		if seq == 1 {
			if _, err := peers[0].conn.Write(bytes.Repeat([]byte{0x42}, 4096)); err != nil {
				t.Fatal(err)
			}
		}
		frame := media.PSFrame{Payload: []byte{0, 0, 1, 0xba, byte(seq)}, Timestamp90k: uint32(seq * 3600), Marker: true, Random: seq == 0}
		if err := fanout.Publish(frame); err != nil {
			t.Fatal(err)
		}
		for i, peer := range peers {
			packet := readPlaybackPacket(t, peer.conn, true)
			if packet.SequenceNumber != uint16(seq) || packet.Timestamp != frame.Timestamp90k || !packet.Marker || !bytes.Equal(packet.Payload, frame.Payload) {
				t.Fatalf("invalid RTP for peer %d, frame %d", i, seq)
			}
		}
	}
	t.Logf("concurrent peers=%d", len(peers))
	sampleTCPPlayback(t, "active")

	for i, peer := range peers {
		if i%2 == 0 {
			if err := peer.conn.CloseWrite(); err != nil {
				t.Fatal(err)
			}
		} else {
			peer.session.requestClose("bye")
		}
	}
	for i, peer := range peers {
		var scratch [1]byte
		if _, err := peer.conn.Read(scratch[:]); err != io.EOF {
			t.Fatalf("peer %d: expected EOF after close, got %v", i, err)
		}
		select {
		case <-peer.done:
		case <-time.After(time.Second):
			t.Fatalf("peer %d: session did not stop after TCP FIN or cancellation", i)
		}
		reason := "bye"
		if i%2 == 0 {
			reason = "peer_closed"
		}
		if peer.session.closeReason != reason {
			t.Fatalf("peer %d closed with %q", i, peer.session.closeReason)
		}
		peer.conn.Close()
	}
	clear(peers)
	handles, workers := sampleTCPPlayback(t, "released")
	if fanout.Active() || workers > initialWorkers {
		t.Fatal("TCP sessions retained subscriptions or background workers")
	}
	if runtime.GOOS == "linux" && handles != initialHandles {
		t.Fatalf("file descriptors before and after: %d -> %d", initialHandles, handles)
	}
	if target.videoFrames.Load() != uint64(2*count) || target.mediaErrors.Load() != 0 {
		t.Fatal("missing media or unexpected media errors")
	}
}

// Keep TCP INVITEs pending without dialing. Sample the receive queues held
// solely by admission, independently of SIP timers and connected senders.
func TestPendingTCPPlaybackResources(t *testing.T) {
	count := *tcpPlaybackPeers
	if count == 0 {
		count = 4
	}
	if count < 2 || count > 512 {
		t.Fatal("tcp-playback-peers must be between 2 and 512")
	}
	for _, queueSize := range []int{64, 1024} {
		t.Run(strconv.Itoa(queueSize), func(t *testing.T) {
			sessions := make([]*outputSession, count)
			defer func() {
				for _, session := range sessions {
					if session != nil {
						session.close()
					}
				}
			}()
			fanout := media.NewLimitedFanout(media.Limits{QueueSize: queueSize, MaxSessions: count})
			target := &targetState{cfg: config.Platform{StreamMode: "main"}, fanout: fanout}
			offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: 1, PayloadType: 96}
			initialHandles, initialWorkers := sampleTCPPlayback(t, "initial")
			for i := range sessions {
				var err error
				sessions[i], _, err = newOutputSession(t.Context(), strconv.Itoa(i), target, offer, nil, "127.0.0.1", "127.0.0.1", nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if fanout.Active() {
				t.Fatal("unacknowledged TCP sessions activated their source")
			}
			if stats := fanout.PSQueueStats(); stats.QueuedFrames != 0 {
				t.Fatalf("unacknowledged queues contain frames: %+v", stats)
			}
			if sub, ok := fanout.SubscribeUnits(t.Context()); ok {
				sub.Stop()
				t.Fatal("pending TCP reservations did not count toward the source limit")
			}
			handles, workers := sampleTCPPlayback(t, "pending")
			if *tcpPlaybackPeers != 0 && (handles > initialHandles || workers > initialWorkers) {
				t.Fatalf("pending TCP reservations opened resources: %d → %d handles, %d → %d workers", initialHandles, handles, initialWorkers, workers)
			}
			for i, session := range sessions {
				session.close()
				sessions[i] = nil
			}
			sampleTCPPlayback(t, "released")
			sub, ok := fanout.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("closed TCP reservations retained their source limit")
			}
			sub.Stop()
		})
	}
}
