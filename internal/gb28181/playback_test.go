package gb28181

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/bits"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

var playbackSoak = flag.Duration("playback-soak", 0, "repeat local SIP playback at 20 calls/s and sample the live heap")
var playbackRotatePort = flag.Bool("playback-rotate-port", false, "use a fresh loopback SIP socket for each call in TestRepeatedPlayback")

func TestPlaybackHistoryBoundAndSteadyState(t *testing.T) {
	var history playbackHistory
	first := history.begin(nil, time.Now())
	for range 70 {
		history.begin(nil, time.Now()).end(404, "unmatched")
	}
	rows := history.snapshot(time.Now())
	if len(rows) != 64 || rows[0].ID != 71 || rows[63].ID != 8 {
		t.Fatalf("unexpected timeline window %+v", rows)
	}
	// An older, still-active writer must not mutate a recycled ring slot.
	first.sdp(true)
	first.answer(media.QueueMonitor{}, status.PlaybackRoute{}, "configured", true)
	first.ack(time.Now())
	first.ready(true)
	frame := media.PSFrame{Marker: true, Random: true, Payload: []byte{1}}
	send := func() {
		first.beforeWrite(frame, false, 0)
		first.sent(frame, time.Now())
	}
	send()
	send()
	if allocs := testing.AllocsPerRun(100, send); allocs != 0 {
		t.Fatalf("per-frame timeline allocations %v", allocs)
	}
	first.end(0, "bye")
	for _, row := range history.snapshot(time.Now()) {
		if row.Reason != "unmatched" || row.VideoFrames != 0 {
			t.Fatalf("old writer modified new call %+v", row)
		}
	}
}

func TestClosedPlaybackSnapshotCache(t *testing.T) {
	var history playbackHistory
	now := time.Now()
	call := history.begin(nil, now)
	call.end(404, "unmatched")
	first := history.snapshot(now)
	if later := history.snapshot(now.Add(time.Minute)); &first[0] != &later[0] {
		t.Fatal("closed timeline was rebuilt without a change")
	}
	if allocs := testing.AllocsPerRun(100, func() { history.snapshot(now) }); allocs != 0 {
		t.Fatalf("closed timeline allocates %v times per read", allocs)
	}
	active := history.begin(nil, now)
	second := history.snapshot(now.Add(time.Second))
	third := history.snapshot(now.Add(2 * time.Second))
	if len(second) != 2 || second[0].ID != 2 || second[0].ElapsedMS != 1000 || third[0].ElapsedMS != 2000 || first[0].ID != 1 {
		t.Fatal("new or active calls did not invalidate the closed timeline")
	}
	active.end(0, "bye")
	fourth := history.snapshot(now.Add(3 * time.Second))
	if fifth := history.snapshot(now.Add(4 * time.Second)); &fourth[0] != &fifth[0] || fourth[0].ClosedMS == nil {
		t.Fatal("closed timeline was not reused after the final call ended")
	}
}

func TestPlaybackTimestampDiagnostics(t *testing.T) {
	call := new(playbackHistory).begin(nil, time.Now())
	video := func(pts, dts uint32) {
		call.sent(media.PSFrame{Marker: true, Timestamp90k: pts, DecodeTime90k: dts}, time.Now())
	}
	video(0xfffffff0, 0xffffffe0)
	video(7200, 0)
	video(3600, 3600)
	call.sent(media.PSFrame{Timestamp90k: 1800}, time.Now())
	if call.data.ReorderedPTS != 1 || call.data.DTSRegressions != 0 || call.data.AudioLeadMS != -20 || call.data.AudioPackets != 1 {
		t.Fatalf("incorrect wrap/B-picture tracking: %+v", call.data)
	}
	video(10800, 1800)
	if call.data.DTSRegressions != 1 {
		t.Fatal("missed backwards decoder clock")
	}
}

func TestConcurrentPlaybackSnapshotsAndExport(t *testing.T) {
	m := &Manager{dialogs: newDialogRegistry(), ctx: t.Context()}
	monitor := status.NewMonitor(time.Now(), 5, nil)
	for i := range 16 {
		m.AddTarget("private-camera-"+strconv.Itoa(i%4), config.Platform{ID: "private-target-" + strconv.Itoa(i)}, nil)
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, target := range m.targets {
		workers.Go(func() {
			<-start
			for i := range 32 {
				call := benchmarkCall(&m.playbacks, target, i%2 == 0)
				id := dialogID{inviteID: inviteID{target: target}}
				entry := &dialogEntry{id: id, confirmed: time.Now(), acked: make(chan struct{}), session: &outputSession{playback: call}}
				close(entry.acked)
				m.dialogs.mu.Lock()
				m.dialogs.entries[id] = entry
				m.dialogs.mu.Unlock()
				frame := media.PSFrame{Marker: true}
				for range 12 {
					call.beforeWrite(frame, false, 0)
					call.sent(frame, time.Now())
				}
				call.end(0, "bye")
				m.dialogs.remove(entry, false)
			}
		})
	}
	workers.Go(func() {
		<-start
		for range 32 {
			monitor.Record(time.Now(), m.Snapshot())
		}
	})
	close(start)
	for range 5 {
		data, err := json.Marshal(monitor.Diagnostics())
		if err != nil || bytes.Contains(data, []byte("private-")) {
			t.Errorf("concurrent export failed privacy check: %v", err)
		}
	}
	workers.Wait()
	final := m.Snapshot()
	if len(final.Sources) != 4 || len(final.Playbacks) != 64 || final.Playbacks[0].ID != 512 {
		t.Fatal("incomplete concurrent timeline")
	}
	for i, source := range final.Sources {
		if source.Sessions != 0 || len(source.Targets) != 4 {
			t.Fatal("retained a dialog or lost a target")
		}
		for j, target := range source.Targets {
			if target.ID != m.targets[4*j+i].cfg.ID {
				t.Fatal("interleaved target ordering changed")
			}
		}
	}
	for _, p := range final.Playbacks {
		if p.ClosedMS == nil || p.VideoFrames != 13 || p.LastVideoMS == nil || p.Reason != "bye" {
			t.Fatalf("inconsistent completed call %+v", p)
		}
	}
}

// MaxSessions=1 makes the very next INVITE fail if any TCP reservation or
// UDP subscription from the previous call is still held.
func TestRepeatedPlayback(t *testing.T) {
	if *playbackSoak < 0 {
		t.Fatal("negative playback duration")
	}
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: 1})
	p := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	// Keep registration out of the media test's SIP response stream.
	reg := p.read(t).(*sip.Request)
	ok := sip.NewResponseFromRequest(reg, 200, "OK", nil)
	settle := max(sip.Timer_J, sip.Timer_L) + time.Second
	lease := 2 * ((*playbackSoak+settle)/time.Second + 60)
	ok.AppendHeader(sip.NewHeader("Expires", strconv.FormatInt(int64(lease), 10)))
	p.send(t, ok)
	waitScheduledTargetState(t, p.manager, "registered")
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	// An ephemeral port can recur. Count actual ports without growing the
	// test harness's live heap in proportion to the number of calls.
	var ports [65536 / 64]uint64
	play := func(call int) {
		t.Helper()
		peer := p
		if *playbackRotatePort {
			conn := listenUDPAt(t, 0)
			defer conn.Close()
			peer = &testPlatform{UDPConn: conn, gateway: p.gateway, manager: p.manager, fanout: fanout}
		}
		port := peer.LocalAddr().(*net.UDPAddr).Port
		ports[port/64] |= 1 << (port % 64)
		peer.playOnce(t, mux, udp, tcp, call)
	}
	pool := p.manager.ua.TransportLayer().Pool("udp")
	listener := p.manager.client.TxRequester.(*sipListener)
	start := time.Now()
	sample := func(phase string, calls int) {
		unique := 0
		for _, mask := range ports {
			unique += bits.OnesCount64(mask)
		}
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		rss, handles := playbackProcessCounters()
		listener.mu.Lock()
		clients, servers := len(listener.clients), len(listener.servers)
		listener.mu.Unlock()
		t.Logf("elapsed=%v calls=%d live_heap=%d KiB runtime_sys=%d KiB rss=%d KiB handles=%d objects=%d goroutines=%d phase=%s distinct_sip_ports=%d udp_pool_entries=%d client_tx=%d server_tx=%d",
			time.Since(start).Round(time.Millisecond), calls, stats.HeapAlloc/1024, stats.Sys/1024, rss/1024, handles, stats.HeapObjects, runtime.NumGoroutine(), phase, unique, pool.Size(), clients, servers)
		if (phase == "settled" || phase == "closed") && (clients != 0 || servers != 0) {
			t.Errorf("%s: retained %d client and %d server transactions", phase, clients, servers)
		}
	}
	calls := 0
	if *playbackSoak > 0 || *playbackRotatePort {
		sample("registered", 0)
	}
	if *playbackSoak > 0 {
		initialWorkers := runtime.NumGoroutine()
		_, initialHandles := playbackProcessCounters()
		initialFDs, fdErr := os.ReadDir("/proc/self/fd")
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for time.Since(start) < *playbackSoak {
			<-ticker.C
			play(calls)
			calls++
			if calls%200 == 0 {
				sample("active", calls)
			}
		}
		if calls%200 != 0 {
			sample("active", calls)
		}
		// UDP transactions remain available for SIP retransmission. Compare
		// with the idle process after their real timers have elapsed.
		time.Sleep(settle)
		sample("settled", calls)
		if workers := runtime.NumGoroutine(); workers > initialWorkers+8 {
			t.Errorf("goroutines after SIP timers settled: %d -> %d", initialWorkers, workers)
		}
		if _, handles := playbackProcessCounters(); initialHandles > 0 && handles > initialHandles+8 {
			t.Errorf("process handles grew after SIP timers settled: %d -> %d", initialHandles, handles)
		}
		if fdErr == nil {
			current, err := os.ReadDir("/proc/self/fd")
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("open descriptors before and after %d calls: %d -> %d", calls, len(initialFDs), len(current))
			if len(current) > len(initialFDs)+2 {
				t.Errorf("open descriptors grew after SIP timers settled")
			}
		}
	} else {
		for ; calls < 24; calls++ {
			play(calls)
		}
		if *playbackRotatePort {
			sample("active", calls)
		}
	}
	if n := pool.Size(); n != 1 {
		t.Fatalf("UDP listener retained %d addresses for %d calls", n, calls)
	}
	p.cancel()
	p.register(t) // reply to the gateway's deregistration
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("media workers did not exit on shutdown")
	}
	if got := p.manager.targets[0].videoFrames.Load(); got != uint64(calls)*3 || fanout.Overflows() != 0 {
		t.Fatalf("completed %d frames for %d calls, overflows=%d", got, calls, fanout.Overflows())
	}
	timeline := p.manager.Snapshot().Playbacks
	if len(timeline) != min(calls, 64) {
		t.Fatalf("retained %d calls after %d invitations", len(timeline), calls)
	}
	for i, row := range timeline {
		if row.ID != uint64(calls-i) || row.Stage != "closed" || row.ExternalDecode != "unknown" ||
			row.SDPMS == nil || row.AnswerMS == nil || row.ACKMS == nil || row.WaitKeyframeMS == nil || row.KeyframeMS == nil ||
			row.FirstVideoMS == nil || row.SecondVideoMS == nil || row.LastVideoMS == nil || row.ClosedMS == nil ||
			row.VideoFrames != 3 || row.Bytes == 0 || *row.SecondVideoMS < *row.FirstVideoMS || *row.LastVideoMS > *row.ClosedMS {
			t.Fatalf("incomplete timeline: %+v", row)
		}
		if (row.Transport == "tcp") != (row.ConnectedMS != nil) || row.Reason != "bye" && row.Reason != "peer_closed" {
			t.Fatalf("wrong transport or close reason: %+v", row)
		}
		if row.Queue.QueuedFrames != 0 || row.Queue.PeakBytes == 0 || row.Queue.PeakFrames == 0 || row.Queue.DroppedFrames != 0 || row.QueuePeakFrames != row.Queue.PeakFrames {
			t.Fatalf("wrong queue history after close: %+v", row.Queue)
		}
	}
	if *playbackSoak > 0 || *playbackRotatePort {
		sample("closed", calls)
	}
	if remaining := pool.Size(); remaining != 0 {
		t.Fatalf("SIP UDP pool retained %d entries after shutdown", remaining)
	}
}

func (p *testPlatform) playOnce(t *testing.T, mux *media.ProgramMuxer, udp *net.UDPConn, tcp *net.TCPListener, call int) {
	t.Helper()
	tag := strconv.Itoa(call)
	if call%3 == 0 {
		p.invite(t, tag, sip.GenerateBranch(), udp)
	} else {
		invite := p.request(sip.INVITE, tag, "", sip.GenerateBranch(), 42)
		invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
		invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\na=rtpmap:96 PS/90000\r\ny=0100000011\r\n", tcp.Addr().(*net.TCPAddr).Port)))
		p.send(t, invite)
		p.expect(t, sip.INVITE, 100)
	}
	local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, tag, local, sip.GenerateBranch(), 42))
	deadline := time.Now().Add(2 * time.Second)
	var conn net.Conn = udp
	if call%3 != 0 {
		if err := tcp.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		stream, err := tcp.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		conn = stream
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	for seq := range 3 {
		pts := int64(3*call+seq) * 3600
		nalu := []byte{0x41, byte(call >> 8), byte(call), byte(seq)}
		if seq == 0 {
			nalu[0] = 0x65
		}
		unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, PTS90k: pts, DTS90k: pts, Random: seq == 0}
		if err := mux.MuxAndPublish(unit, p.fanout); err != nil {
			t.Fatal(err)
		}
		packet := readPlaybackPacket(t, conn, conn != udp)
		if packet.Timestamp != uint32(pts) || packet.SequenceNumber != uint16(seq) || packet.SSRC != 100000011 ||
			!packet.Marker || !bytes.HasSuffix(packet.Payload, nalu) {
			t.Fatalf("call %d frame %d: stale or corrupt PS/RTP", call, seq)
		}
	}
	if call%3 == 2 {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		p.send(t, p.request(sip.BYE, tag, local, sip.GenerateBranch(), 43))
		p.expect(t, sip.BYE, 200)
		if conn != udp {
			if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("call %d: expected TCP EOF after BYE, got %v", call, err)
			}
		}
	}
	for {
		r := p.manager.dialogs
		r.mu.Lock()
		dialogs := len(r.pending) + len(r.entries)
		r.mu.Unlock()
		a := p.manager.allocator
		a.mu.Lock()
		ports := len(a.allocated)
		a.mu.Unlock()
		if dialogs == 0 && ports == 0 && !p.fanout.Active() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("call %d retained %d dialogs, %d ports, active=%t", call, dialogs, ports, p.fanout.Active())
		}
		time.Sleep(time.Millisecond)
	}
}

func readPlaybackPacket(t *testing.T, conn io.Reader, tcp bool) rtp.Packet {
	t.Helper()
	packet, err := decodePlaybackPacket(conn, tcp)
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

func decodePlaybackPacket(conn io.Reader, tcp bool) (rtp.Packet, error) {
	buf := make([]byte, 1500)
	if tcp {
		var length uint16
		if err := binary.Read(conn, binary.BigEndian, &length); err != nil || int(length) > len(buf) {
			return rtp.Packet{}, fmt.Errorf("invalid TCP record length %d: %v", length, err)
		}
		buf = buf[:length]
		if _, err := io.ReadFull(conn, buf); err != nil {
			return rtp.Packet{}, err
		}
	} else {
		n, err := conn.Read(buf)
		if err != nil {
			return rtp.Packet{}, err
		}
		buf = buf[:n]
	}
	var packet rtp.Packet
	if err := packet.Unmarshal(buf); err != nil {
		return rtp.Packet{}, err
	}
	return packet, nil
}

func TestPlaybackVideoTiming(t *testing.T) {
	fanout := media.NewFanout(4)
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	history := new(playbackHistory)
	call := history.begin(nil, start)
	for i, size := range []int{128, 600 << 10, 256} {
		payload := make([]byte, size)
		payload[0] = 0x65
		unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{payload}, Random: true, Received: time.Now().Add(-100 * time.Millisecond), PTS90k: int64(i) * 3600, DTS90k: int64(i) * 3600}
		if err := mux.MuxAndPublish(unit, fanout); err != nil {
			t.Fatal(err)
		}
		frame := <-sub.C
		before := time.Now().Add(time.Duration([]int{10, 200, 210}[i]) * time.Millisecond)
		call.videoWriteStart = before
		call.sent(frame, before.Add(5*time.Millisecond))
		frame.Release()
	}
	timing := call.data.VideoTiming
	if timing.Samples != 3 || timing.MaxProcessingMS < 100 || timing.MaxQueueMS < 210 || timing.MaxTotalMS < 315 || timing.GapWriteMS != 5 || timing.GapQueueMS < 200 || timing.GapProcessingMS < 100 || timing.GapAtMS < 205 {
		t.Fatalf("unexpected per-frame timing: %+v", timing)
	}
	call.sent(media.PSFrame{Marker: true}, call.last.Add(time.Second))
	if call.data.VideoTiming.GapAtMS != 0 || call.data.VideoTiming.Samples != 3 {
		t.Fatal("unmeasured longest gap inherited older frame timing")
	}
	call.end(0, "bye")
	if history.snapshot(time.Now())[0].VideoTiming != call.data.VideoTiming {
		t.Fatal("retired dialog lost stage peaks")
	}
}

func TestPlaybackOngoingVideoGapWithAudio(t *testing.T) {
	var history playbackHistory
	start := time.Now().Add(-10 * time.Second)
	call := history.begin(nil, start)
	video := media.PSFrame{Marker: true}
	call.sent(video, start)
	call.sent(video, start.Add(40*time.Millisecond))
	call.sent(media.PSFrame{}, start.Add(4*time.Second))
	row := history.snapshot(start.Add(4050 * time.Millisecond))[0]
	if row.VideoGapMS != 4010 || row.AudioGapMS != 50 || row.MaxVideoGapMS != 40 {
		t.Fatal(row)
	}
	call.sent(video, start.Add(4100*time.Millisecond))
	row = history.snapshot(start.Add(4110 * time.Millisecond))[0]
	if row.VideoGapMS != 10 || row.AudioGapMS != 110 || row.MaxVideoGapMS != 4060 {
		t.Fatal(row)
	}
	call.end(0, "bye")
	row = history.snapshot(time.Now().Add(time.Hour))[0]
	if row.AudioGapMS != *row.ClosedMS-4000 || row.VideoGapMS != *row.ClosedMS-4100 {
		t.Fatal(row)
	}
}
