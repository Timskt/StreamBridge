package gb28181

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func observedPlayback(t testing.TB, m *Manager, name string) (status.Playback, *dialogEntry) {
	t.Helper()
	target := &targetState{sourceID: "source", cfg: config.Platform{ID: name}, generation: status.NewGeneration()}
	call := m.playbacks.begin(target, time.Now())
	call.sdp(true)
	call.answer(media.QueueMonitor{}, status.PlaybackRoute{}, "configured", true)
	call.ack(time.Now())
	call.ready(true)
	// This socket is only a stable identity. Synthetic tests inject a reader
	// instead of doing OS I/O inside the simulated clock.
	session := &outputSession{ctx: t.Context(), playback: call, writer: &RTPWriter{tcp: new(net.TCPConn)}}
	entry := &dialogEntry{id: dialogID{inviteID: inviteID{target: target}}, session: session, acked: make(chan struct{})}
	close(entry.acked)
	m.dialogs.entries[entry.id] = entry
	return call.snapshot(time.Now(), new(int64)), entry
}

func TestTCPObservationLimitsAndAvailability(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewLocalManager(nil)
		first, _ := observedPlayback(t, m, "first")
		second, _ := observedPlayback(t, m, "second")
		m.Snapshot()
		if m.tcpObserver.cache != nil {
			t.Fatal("ordinary status initialized the on-demand TCP cache")
		}
		calls := 0
		read := func(*net.TCPConn) *status.TCPSample {
			calls++
			if calls == 2 {
				return nil
			}
			return &status.TCPSample{RTTUS: uint32(calls), SendWindowBytes: new(uint32)}
		}
		firstResult := m.samplePlaybackTCP(&first, read)
		if firstResult.State != "sampled" || firstResult.SampledUnixMS != time.Now().UnixMilli() || firstResult.Socket.RTTUS != 1 {
			t.Fatalf("initial observation: %+v", firstResult)
		}
		data, err := json.Marshal(firstResult)
		if err != nil || !bytes.Contains(data, []byte(`"send_window_bytes":0`)) || bytes.Contains(data, []byte("unsent_bytes")) || bytes.Contains(data, []byte("source")) || bytes.Contains(data, []byte("first")) {
			t.Fatalf("measured zero, optional counters or redaction lost: %s (%v)", data, err)
		}
		time.Sleep(249 * time.Millisecond)
		if got := m.samplePlaybackTCP(&second, read); got.State != "busy" || got.Socket != nil || got.SampledUnixMS != 0 {
			t.Fatalf("global sample rate: %+v", got)
		}
		time.Sleep(time.Millisecond)
		missing := m.samplePlaybackTCP(&second, read)
		if missing.State != "unavailable" || missing.Socket != nil || missing.SampledUnixMS != time.Now().UnixMilli() {
			t.Fatalf("unsupported socket: %+v", missing)
		}
		if got := m.samplePlaybackTCP(&second, read); *got != *missing {
			t.Fatal("unsupported socket was retried immediately")
		}
		time.Sleep(1749 * time.Millisecond)
		copyOfFirst := first
		if got := m.samplePlaybackTCP(&copyOfFirst, read); *got != *firstResult || calls != 2 {
			t.Fatalf("cache did not retain the original sample: %+v", got)
		}
		time.Sleep(time.Millisecond)
		if got := m.samplePlaybackTCP(&first, read); got.State != "sampled" || got.SampledUnixMS-firstResult.SampledUnixMS != 2000 || got.Socket.RTTUS != 3 || calls != 3 {
			t.Fatalf("expired observation: %+v", got)
		}
	})
}

func TestTCPObservationRejectsStalePlayback(t *testing.T) {
	m := NewLocalManager(nil)
	row, entry := observedPlayback(t, m, "selected")
	read := func(*net.TCPConn) *status.TCPSample { return &status.TCPSample{} }
	if got := m.samplePlaybackTCP(&row, read); got.State != "sampled" {
		t.Fatal(got.State)
	}
	inactive := func(r *status.Playback) {
		t.Helper()
		got := m.samplePlaybackTCP(r, read)
		if got.State != "inactive" || got.Socket != nil || got.SampledUnixMS != 0 {
			t.Fatalf("inactive observation: %+v", got)
		}
	}
	inactive(nil)
	for _, change := range []func(*status.Playback){
		func(r *status.Playback) { r.ID = 0 }, func(r *status.Playback) { r.ID += 64 },
		func(r *status.Playback) { r.TargetGeneration++ }, func(r *status.Playback) { r.StartedUnixMS++ },
		func(r *status.Playback) { r.Source = "other" }, func(r *status.Playback) { r.Target = "other" },
		func(r *status.Playback) { r.Transport = "udp" }, func(r *status.Playback) { r.ConnectedMS = nil },
		func(r *status.Playback) { r.ClosedMS = new(int64) },
	} {
		stale := row
		change(&stale)
		inactive(&stale)
	}
	for range len(m.playbacks.recent) {
		m.playbacks.begin(nil, time.Now()).end(404, "unmatched")
	}
	inactive(&row)
	if entry.session.ctx.Err() != nil || entry.session.playback.snapshot(time.Now(), new(int64)).ClosedMS != nil {
		t.Fatal("ring eviction terminated a live session")
	}
}

func TestTCPObservationDoesNotBlockSessionClose(t *testing.T) {
	m := NewLocalManager(nil)
	row, entry := observedPlayback(t, m, "selected")
	started := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	result := make(chan *status.TCPObservation, 1)
	go func() {
		result <- m.samplePlaybackTCP(&row, func(*net.TCPConn) *status.TCPSample {
			close(started)
			<-release
			return &status.TCPSample{RTTUS: 1}
		})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("sample did not start")
	}
	for _, lock := range []*sync.Mutex{&m.mu, &m.dialogs.mu, &m.playbacks.mu, &entry.session.playback.mu, &entry.session.writeMu, &entry.session.inputMu} {
		if !lock.TryLock() {
			t.Fatal("sampling held a session, routing or status lock")
		}
		lock.Unlock()
	}
	if got := m.SamplePlaybackTCP(&row); got.State != "busy" || got.Socket != nil {
		t.Fatal("parallel query was not bounded")
	}
	m.dialogs.remove(entry, false)
	entry.session.playback.end(0, "bye")
	unblock()
	if got := <-result; got.State != "inactive" || got.Socket != nil || got.SampledUnixMS != 0 {
		t.Fatalf("query crossed BYE: %+v", got)
	}
}

// Observe both kinds of backpressure: Write is still blocked, or Write has
// already returned while the receiver has not drained the kernel buffers.
func TestTCPObservationOnWire(t *testing.T) {
	states := []string{"writing"}
	// Only Linux exposes unsent bytes separately. Other stacks may hold
	// Write until the peer has reopened its window.
	if runtime.GOOS == "linux" {
		states = append(states, "buffered")
	}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			platform := startPlatformWithAckTimeout(t, 0, 2*time.Second)
			platform.register(t)
			peer := inviteBurstPeer(t, platform, "observation", nil)
			manager := platform.manager
			pending := manager.Snapshot().Playbacks[0]
			if got := manager.SamplePlaybackTCP(&pending); got.State != "inactive" || got.Socket != nil {
				t.Fatalf("before ACK: %+v", got)
			}
			peer.ack(t)
			peer.limitWindow(t, manager.targets[0])
			size := 2 << 20
			if state == "buffered" {
				// Keep a complete frame in the sender's kernel queue. The
				// gateway's own subscriber queue should already be empty.
				sender := manager.dialogs.sessionsForTarget(manager.targets[0])[0].writer.tcp.(*net.TCPConn)
				if err := sender.SetWriteBuffer(256 << 10); err != nil {
					t.Fatal(err)
				}
				if err := peer.conn.SetReadBuffer(8 << 10); err != nil {
					t.Fatal(err)
				}
				size = 128 << 10
			}
			mux, err := media.NewProgramMuxer(media.CodecH264, "")
			if err != nil {
				t.Fatal(err)
			}
			picture := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{bytes.Repeat([]byte{0x65}, size)}, Random: true, PTS90k: 90000, DTS90k: 90000}
			if err := mux.MuxAndPublish(picture, platform.fanout); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var row status.Playback
			for {
				row = manager.Snapshot().Playbacks[0]
				if state == "writing" && row.TCPWriteMS >= 50 || state == "buffered" && row.VideoFrames == 1 {
					break
				}
				if ctx.Err() != nil {
					t.Fatalf("write did not reach %s: %+v", state, row)
				}
				time.Sleep(time.Millisecond)
			}
			if row.Queue.QueuedFrames != 0 || row.TCPFailure != nil || manager.tcpObserver.cache != nil {
				t.Fatal("ordinary status sampled or retained a subscriber frame")
			}
			answer := make(chan *status.TCPObservation, 1)
			go func() { answer <- manager.SamplePlaybackTCP(&row) }()
			var got *status.TCPObservation
			select {
			case got = <-answer:
			case <-ctx.Done():
				t.Fatal("TCP query waited for the writer")
			}
			if got.PlaybackID != row.ID || got.StartedUnixMS != row.StartedUnixMS || got.SampledUnixMS < row.StartedUnixMS || got.State != "sampled" && got.State != "unavailable" {
				t.Fatalf("missing TCP observation: %+v", got)
			}
			if runtime.GOOS == "linux" {
				socket := got.Socket
				if socket == nil || socket.UnsentBytes == nil || socket.UnackedSegments == nil || *socket.UnsentBytes == 0 && *socket.UnackedSegments == 0 {
					t.Fatalf("missing Linux backlog: %+v", socket)
				}
				t.Logf("written frames=%d write=%d ms app queue=%d unsent=%d bytes unacked=%d segments", row.VideoFrames, row.TCPWriteMS, row.Queue.QueuedFrames, *socket.UnsentBytes, *socket.UnackedSegments)
			}
			if again := manager.SamplePlaybackTCP(&row); *again != *got {
				t.Fatal("query was not cached")
			}
			// Re-open the receive window after observing the deliberate stall.
			if err := peer.conn.SetReadBuffer(256 << 10); err != nil {
				t.Fatal(err)
			}
			if peer.receive(t, true) != 90000 || !bytes.Contains(peer.ps, picture.NALUs[0][:64]) {
				t.Fatal("query interrupted initial PS frame")
			}
			picture.NALUs = [][]byte{{0x41, 4, 5, 6}}
			picture.Random = false
			picture.PTS90k, picture.DTS90k = 93600, 93600
			if err := mux.MuxAndPublish(picture, platform.fanout); err != nil {
				t.Fatal(err)
			}
			if peer.receive(t, true) != 93600 || !bytes.HasSuffix(peer.ps, picture.NALUs[0]) {
				t.Fatal("query interrupted subsequent RTP clock or payload")
			}
			peer.bye(t)
			if closed := manager.SamplePlaybackTCP(&row); closed.State != "inactive" || closed.Socket != nil {
				t.Fatalf("cache outlived BYE: %+v", closed)
			}
			platform.cancel()
			platform.register(t)
		})
	}
}

func BenchmarkTCPObservationCached(b *testing.B) {
	for _, active := range []int{1, 512} {
		b.Run(strconv.Itoa(active), func(b *testing.B) {
			m := NewLocalManager(nil)
			for i := range active - 1 {
				observedPlayback(b, m, strconv.Itoa(i))
			}
			row, _ := observedPlayback(b, m, "selected")
			read := func(*net.TCPConn) *status.TCPSample { return &status.TCPSample{RTTUS: 1} }
			m.samplePlaybackTCP(&row, read)
			b.ReportAllocs()
			for b.Loop() {
				if got := m.samplePlaybackTCP(&row, read); got.State != "sampled" {
					b.Fatal(got.State)
				}
			}
			b.ReportMetric(float64(reflect.TypeFor[tcpObserver]().Size()), "B/manager")
			b.ReportMetric(float64(reflect.TypeFor[tcpSampleCache]().Size()), "B/cache")
		})
	}
}

// Measure one OS read on an established loopback connection, independently
// of the rate-limited manager and HTTP request handling.
func BenchmarkTCPObservationSocket(b *testing.B) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		b.Fatal(err)
	}
	defer listener.Close()
	sender, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		b.Fatal(err)
	}
	defer sender.Close()
	receiver, err := listener.AcceptTCP()
	if err != nil {
		b.Fatal(err)
	}
	defer receiver.Close()
	b.ReportAllocs()
	for b.Loop() {
		if inspectTCP(sender) == nil {
			b.Fatal("socket sampling unavailable")
		}
	}
}
