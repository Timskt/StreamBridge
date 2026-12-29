package gb28181

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

type pipeReceiver struct {
	session *outputSession
	stream  *bufio.Reader
	seq     uint16
	done    chan struct{}
}

func (r *pipeReceiver) expectFrame(t *testing.T, frame media.PSFrame) {
	t.Helper()
	var got []byte
	for {
		var size uint16
		if err := binary.Read(r.stream, binary.BigEndian, &size); err != nil {
			t.Fatalf("%s: read RTP length for timestamp %d: %v", r.session.callID, frame.Timestamp90k, err)
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r.stream, data); err != nil {
			t.Fatal(err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(data); err != nil {
			t.Fatal(err)
		}
		if packet.Timestamp != frame.Timestamp90k || packet.SequenceNumber != r.seq {
			t.Fatalf("%s: got RTP timestamp/sequence %d/%d, want %d/%d", r.session.callID, packet.Timestamp, packet.SequenceNumber, frame.Timestamp90k, r.seq)
		}
		r.seq++
		got = append(got, packet.Payload...)
		if packet.Marker {
			break
		}
	}
	if !bytes.Equal(got, frame.Payload) {
		t.Fatalf("%s: corrupt PS frame at timestamp %d, got %d bytes, want %d", r.session.callID, frame.Timestamp90k, len(got), len(frame.Payload))
	}
}

func startPipeReceiver(t *testing.T, fanout *media.Fanout, id string) *pipeReceiver {
	t.Helper()
	target := &targetState{cfg: config.Platform{ID: id, StreamMode: "main"}, fanout: fanout}
	offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: 9000, PayloadType: 96}
	session, _, err := newOutputSession(t.Context(), id, target, offer, nil, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	sender, receiver := net.Pipe()
	t.Cleanup(func() {
		session.close()
		receiver.Close()
	})
	if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	r := &pipeReceiver{session: session, stream: bufio.NewReaderSize(receiver, 16), done: make(chan struct{})}
	call := new(playbackHistory).begin(target, time.Now())
	call.sdp(true)
	call.answer(session.subscriber.QueueMonitor(), "configured", true)
	call.ack(time.Now())
	session.playback = call
	session.subscriber.Start()
	go func() {
		defer close(r.done)
		session.serveTCP(sender)
	}()
	return r
}

func TestOutputSessionTCPBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fanout := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 2})
		slow := startPipeReceiver(t, fanout, "slow")
		healthy := startPipeReceiver(t, fanout, "healthy")
		epoch := fanout.KeyframeEpoch()
		mux, err := media.NewProgramMuxer(media.CodecH264, "")
		if err != nil {
			t.Fatal(err)
		}
		reference, err := media.NewProgramMuxer(media.CodecH264, "")
		if err != nil {
			t.Fatal(err)
		}
		publish := func(id byte, key bool) media.PSFrame {
			t.Helper()
			// Each frame spans multiple TCP batches, including a tail that the
			// blocked writer still needs to read from the original PS payload.
			nalu := bytes.Repeat([]byte{id}, 3*tcpBatchSize)
			nalu[0] = 0x41
			if key {
				nalu[0] = 0x65
			}
			pts := int64(id) * 3600
			unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, PTS90k: pts, DTS90k: pts, Random: key}
			want, err := reference.Mux(unit)
			if err != nil || len(want) != 1 {
				t.Fatalf("reference frame: %v", err)
			}
			if err := mux.MuxAndPublish(unit, fanout); err != nil {
				t.Fatal(err)
			}
			healthy.expectFrame(t, want[0])
			return want[0]
		}

		// Peek confirms Write has started. The small reader leaves the rest
		// of the first batch blocked on the unbuffered pipe.
		first := publish(1, true)
		if _, err := slow.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		publish(2, false)
		publish(3, false)
		publish(4, false)
		if got := fanout.Overflows(); got != 1 {
			t.Fatalf("got %d queue overflows, want one on the slow session", got)
		}
		stats := slow.session.playback.snapshot(time.Now(), new(int64))
		if queue := stats.Queue; queue.FrameOverflows != 1 || queue.DroppedVideo != 2 || queue.PeakFrames != 2 || queue.QueuedFrames != 1 || queue.RecoveryEvents != 1 {
			t.Fatalf("blocked writer loss was not attributed to its dialog: %+v", queue)
		}
		if queue := healthy.session.playback.snapshot(time.Now(), new(int64)).Queue; queue.Overflows != 0 || queue.DroppedFrames != 0 {
			t.Fatalf("healthy writer inherited another dialog's loss: %+v", queue)
		}
		if fanout.KeyframeEpoch() != epoch {
			t.Fatal("requested a keyframe while the writer was blocked")
		}
		slow.expectFrame(t, first)
		synctest.Wait()
		if fanout.KeyframeEpoch() != epoch+1 {
			t.Fatal("recovered writer did not request a fresh keyframe")
		}
		publish(5, false)
		synctest.Wait()
		// Even main mode must skip dependent pictures until a fresh keyframe.
		slow.expectFrame(t, publish(6, true))
		slow.expectFrame(t, publish(7, false))

		publish(8, false)
		if _, err := slow.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		publish(9, false)
		slow.session.close()
		synctest.Wait()
		select {
		case <-slow.done:
		default:
			t.Fatal("closing the session did not interrupt the pending TCP write")
		}
		if got := slow.session.target.videoFrames.Load(); got != 3 {
			t.Fatalf("slow session counted %d completed frames, want 3", got)
		}
		replacement, ok := fanout.Reserve(t.Context())
		if !ok {
			t.Fatal("the cancelled session still occupies a subscription slot")
		}
		replacement.Stop()
		publish(10, false)
		healthy.session.close()
		synctest.Wait()
		if fanout.Active() {
			t.Fatal("fanout still active after both sessions closed")
		}
	})
}

func TestOutputSessionTCPStaleQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fanout := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxAge: 100 * time.Millisecond})
		r := startPipeReceiver(t, fanout, "delayed")
		key := media.PSFrame{Payload: bytes.Repeat([]byte{1}, 100), Marker: true, Random: true}
		fanout.Publish(key)
		if _, err := r.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		fanout.Publish(key)
		time.Sleep(150 * time.Millisecond)
		r.expectFrame(t, key)
		synctest.Wait() // expire the queued keyframe with no new publication
		if len(r.session.subscriber.C) != 0 || fanout.Overflows() != 0 {
			t.Fatal("expected the reader to discard a stale frame")
		}
		if q := r.session.playback.snapshot(time.Now(), new(int64)).Queue; q.ExpiredFrames != 1 || q.DroppedVideo != 1 || q.RecoveryEvents != 1 || q.Overflows != 0 {
			t.Fatalf("consumer-side expiry misclassified: %+v", q)
		}
		epoch := fanout.KeyframeEpoch()
		for i := range 3 {
			fanout.Publish(media.PSFrame{Payload: []byte{2}, Marker: true, RecoveryRequired: i > 0, Discontinuity: i > 0})
			synctest.Wait()
		}
		if fanout.KeyframeEpoch() != epoch+1 {
			t.Fatal("multiple drops during a single wait should request one keyframe")
		}
		key.Timestamp90k = 90000
		fanout.Publish(key)
		r.expectFrame(t, key)
	})
}

func TestPlaybackQueueFollowsReplacementAcrossACKAndClose(t *testing.T) {
	old := media.NewFanout(1)
	first := media.NewFanout(3)
	second := media.NewFanout(2)
	target := &targetState{cfg: config.Platform{ID: "queue"}, fanout: old}
	offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: 9000, PayloadType: 96}
	session, _, err := newOutputSession(t.Context(), "queue", target, offer, nil, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()
	var history playbackHistory
	call := history.begin(target, time.Now())
	session.playback = call
	call.sdp(true)
	call.answer(session.currentInput().QueueMonitor(), "configured", true)
	switchTo := func(next *media.Fanout) {
		t.Helper()
		sub, ok := next.Reserve(session.ctx)
		if !ok || !session.replaceInput(sub) {
			t.Fatal("failed to replace dialog input")
		}
	}
	frame := media.PSFrame{Codec: media.CodecH264, Marker: true, Payload: []byte{1, 2, 3}}
	old.Publish(frame)
	switchTo(first)
	first.Publish(frame)
	if q := history.snapshot(time.Now())[0].Queue; q != (media.QueueStats{}) || old.Active() || first.Active() {
		t.Fatalf("pending ACK accumulated media: %+v", q)
	}
	call.ack(time.Now())
	session.startInput()
	for range 5 {
		first.Publish(frame)
	}
	if q := history.snapshot(time.Now())[0].Queue; q.QueuedFrames != 2 || q.PeakFrames != 3 || q.PeakBytes != 9 || q.DroppedFrames != 3 {
		t.Fatalf("wrong initial branch: %+v", q)
	}
	switchTo(second)
	if first.Active() || !second.Active() || history.snapshot(time.Now())[0].QueuedFrames != 0 {
		t.Fatal("retired queue still affects live depth")
	}
	frame.Payload = make([]byte, 8)
	for range 3 {
		second.Publish(frame)
	}
	want := media.QueueStats{QueuedFrames: 1, PeakFrames: 3, PeakBytes: 16, Overflows: 2, FrameOverflows: 2, DroppedFrames: 5, DroppedVideo: 5, RecoveryEvents: 2}
	for range 3 {
		row := history.snapshot(time.Now())[0]
		var counters sessionStats
		call.addStats(&counters, time.Now())
		if row.Queue != want || row.QueuedFrames != 1 || row.QueuePeakFrames != 3 || counters.queued != 1 || counters.queuePeakFrames != 3 {
			t.Fatalf("repeated reads merged stale depths or counted twice: %+v", row)
		}
	}
	session.closeWithReason("bye")
	want.QueuedFrames = 0
	if row := history.snapshot(time.Now())[0]; row.Queue != want || row.QueuedFrames != 0 || row.QueuePeakFrames != 3 || row.Stage != "closed" || second.Active() || call.queue != (media.QueueMonitor{}) {
		t.Fatalf("final queue history lost or still live: %+v", row)
	}
}

func TestOutputSessionTCPWriteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fanout := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 1})
		slow := startPipeReceiver(t, fanout, "stalled")
		publishTestKeyframe(t, fanout)
		if _, err := slow.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		publishTestKeyframe(t, fanout)
		time.Sleep(5*time.Second - time.Millisecond)
		synctest.Wait()
		live := slow.session.playback.snapshot(time.Now(), new(int64))
		if live.TCPWriteMS != 4999 || live.QueuePeakFrames != 1 || live.VideoFrames != 0 || live.KeyframeMS == nil {
			t.Fatalf("blocked writer invisible: %+v", live)
		}
		if !fanout.Active() {
			t.Fatal("write ended before the per-frame deadline")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		select {
		case <-slow.done:
		default:
			t.Fatal("write timeout did not close both halves of TCP")
		}
		if fanout.Active() || len(slow.session.subscriber.C) != 0 || slow.session.target.videoFrames.Load() != 0 {
			t.Fatal("stalled writer retained media or counted a partial frame")
		}
		closed := slow.session.playback.snapshot(time.Now(), new(int64))
		if closed.Stage != "closed" || closed.Reason != "tcp_timeout" || closed.MaxTCPWriteMS != 5000 || closed.TCPSlowWrites != 1 || closed.VideoFrames != 0 {
			t.Fatalf("timeout not retained: %+v", closed)
		}
		if failure := closed.TCPFailure; failure == nil || !failure.Video || !failure.Keyframe || failure.WrittenBytes != 16 ||
			failure.FrameBytes <= failure.WrittenBytes || failure.Socket != nil {
			t.Fatalf("bad partial write observation: %+v", failure)
		}
		next := startPipeReceiver(t, fanout, "replacement")
		frame := media.PSFrame{Payload: []byte{0, 0, 1, 0xba}, Marker: true, Random: true}
		fanout.Publish(frame)
		next.expectFrame(t, frame)
	})
}

// A real receiver accepts the connection but never drains its window. Check
// the complete session path, including the OS observation before close.
func TestTCPReceiverStopsReading(t *testing.T) {
	server, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	sender, err := net.DialTCP("tcp4", nil, server.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	receiver, err := server.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	if err := receiver.SetReadBuffer(8192); err != nil {
		t.Fatal(err)
	}
	if err := sender.SetWriteBuffer(16384); err != nil {
		t.Fatal(err)
	}
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: 1})
	target := &targetState{cfg: config.Platform{ID: "blocked"}, fanout: fanout}
	offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: server.Addr().(*net.TCPAddr).Port, PayloadType: 96}
	session, _, err := newOutputSession(t.Context(), "stop-reading", target, offer, nil, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()
	call := new(playbackHistory).begin(target, time.Now())
	call.sdp(true)
	call.answer(session.subscriber.QueueMonitor(), "configured", true)
	call.ack(time.Now())
	session.playback = call
	session.startInput()
	done := make(chan struct{})
	go func() {
		defer close(done)
		session.serveTCP(sender)
	}()
	const size = 2 << 20
	fanout.Publish(media.PSFrame{Payload: make([]byte, size), Marker: true, Random: true})
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("session still active after write deadline")
	}
	closed := call.snapshot(time.Now(), new(int64))
	failure := closed.TCPFailure
	if closed.Reason != "tcp_timeout" || closed.VideoFrames != 0 || closed.Bytes != 0 || fanout.Active() || failure == nil {
		t.Fatalf("bad timeout: %+v", closed)
	}
	if failure.FrameBytes != size+14*((size+1399)/1400) || failure.WrittenBytes >= failure.FrameBytes || !failure.Keyframe {
		t.Fatalf("incorrect wire progress: %+v", failure)
	}
	t.Logf("incomplete keyframe: wrote %d/%d wire bytes after %d ms", failure.WrittenBytes, failure.FrameBytes, closed.MaxTCPWriteMS)
	if sample := failure.Socket; sample != nil {
		if sample.SendWindowBytes != nil {
			t.Logf("peer window %d bytes, RTT %d us, retransmitted %d bytes", *sample.SendWindowBytes, sample.RTTUS, sample.RetransmittedBytes)
		}
		if runtime.GOOS == "linux" {
			if sample.Backoff == nil || sample.Timeouts != nil || sample.SendMSSBytes == nil || *sample.SendMSSBytes == 0 ||
				sample.CongestionWindowBytes == nil || *sample.CongestionWindowBytes < uint64(*sample.SendMSSBytes) {
				t.Fatalf("invalid Linux congestion counters: %+v", sample)
			}
			t.Logf("MSS %d, cwnd %d bytes, backoff %d", *sample.SendMSSBytes, *sample.CongestionWindowBytes, *sample.Backoff)
		}
		// Once handed to TCP, a segment awaiting an ACK is no longer
		// in notsent_bytes. Either state can fill the send buffer.
		if runtime.GOOS == "linux" && (sample.UnsentBytes == nil || sample.UnackedSegments == nil ||
			*sample.UnsentBytes == 0 && *sample.UnackedSegments == 0) {
			t.Fatal("missing queued or unacknowledged data on Linux")
		}
	} else if runtime.GOOS == "linux" {
		t.Fatal("no TCP_INFO for stalled loopback socket")
	}
}
