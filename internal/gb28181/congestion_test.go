package gb28181

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os/exec"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

type pipeReceiver struct {
	session *outputSession
	stream  *bufio.Reader
	seq     uint16
	done    chan struct{}
}

func (r *pipeReceiver) expectFrame(t *testing.T, frame media.PSFrame) []byte {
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
	return got
}

func startPipeReceiver(t *testing.T, fanout *media.Fanout, id string) *pipeReceiver {
	t.Helper()
	return startPipeHistoryReceiver(t, fanout, id, new(playbackHistory), time.Second)
}

func startPipeHistoryReceiver(t *testing.T, fanout *media.Fanout, id string, history *playbackHistory, timeout time.Duration) *pipeReceiver {
	t.Helper()
	target := &targetState{sourceID: "camera", cfg: config.Platform{ID: id, StreamMode: "main"}, fanout: fanout}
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
	if err := receiver.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatal(err)
	}
	r := &pipeReceiver{session: session, stream: bufio.NewReaderSize(receiver, 16), done: make(chan struct{})}
	call := history.begin(target, time.Now())
	call.sdp(true)
	call.answer(session.subscriber.QueueMonitor(), status.PlaybackRoute{}, "configured", true)
	call.ack(time.Now())
	session.playback = call
	session.startInput()
	go func() {
		defer close(r.done)
		session.serveTCP(sender)
	}()
	return r
}

func TestMediaWindowBlockedPeerAndDecodedRecovery(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	units, expected := playbackSample(t, ff, "320x240", playbackGOP+16)
	var continuous, recovered []byte
	synctest.Test(t, func(t *testing.T) {
		var history playbackHistory
		fanout := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 2})
		slow := startPipeHistoryReceiver(t, fanout, "slow", &history, 4*time.Second)
		fast := startPipeHistoryReceiver(t, fanout, "fast", &history, 4*time.Second)
		start := time.Now()
		monitor := status.NewMonitor(start, 5, nil)
		monitor.EnableMediaWindow()
		sample := func(count int) status.Snapshot {
			synctest.Wait()
			now := time.Now()
			monitor.Record(now, status.Snapshot{Running: true, Sources: []status.Source{{ID: "camera", State: "streaming",
				Connection: start, Flow: status.Flow{Generation: 1, VideoFrames: uint64(count)}, PSQueue: fanout.PSQueueStats()}},
				Playbacks: history.snapshot(now)})
			return monitor.Current()
		}
		sample(0)
		mux, err := media.NewProgramMuxer(media.CodecH264, "")
		if err != nil {
			t.Fatal(err)
		}
		var first media.PSFrame
		for i, unit := range units {
			unit.PTS90k = int64(i) * playbackTicks
			unit.DTS90k = unit.PTS90k
			frames, err := mux.Mux(unit)
			if err != nil || len(frames) != 1 {
				t.Fatalf("mux frame %d: %v", i, err)
			}
			frame := frames[0]
			fanout.Publish(frame)
			continuous = append(continuous, fast.expectFrame(t, frame)...)
			if i == 0 {
				first = frame
				if _, err := slow.stream.Peek(2); err != nil {
					t.Fatal(err)
				}
			}
			if i >= playbackGOP {
				recovered = append(recovered, slow.expectFrame(t, frame)...)
			}
			time.Sleep(playbackStep)
			switch i + 1 {
			case 10:
				snap := sample(10)
				w := snap.MediaWindow
				healthy, blocked := w.Playbacks[0], w.Playbacks[1]
				if w.ElapsedMS != 400 || *w.Inputs[0].Frames != 10 || *healthy.WrittenFrames != 10 || *blocked.WrittenFrames != 0 ||
					*healthy.Queue.DiscardedVideo != 0 || *blocked.Queue.DiscardedVideo != 8 || *w.Inputs[0].PSQueue.DiscardedVideo != 8 ||
					*blocked.SlowWrites != 0 || snap.Playbacks[1].TCPWriteMS != 400 || snap.Playbacks[1].ExternalDecode != "unknown" {
					t.Fatalf("blocked peer caused false attribution: %+v %+v %+v", healthy, blocked, snap.Playbacks[1])
				}
				slow.expectFrame(t, first)
				synctest.Wait()
			case playbackGOP:
				w := sample(playbackGOP).MediaWindow
				if *w.Playbacks[0].WrittenFrames != playbackGOP-10 || *w.Playbacks[1].WrittenFrames != 1 || *w.Playbacks[1].SlowWrites != 1 {
					t.Fatalf("receiver did not wait for random access: %+v", w.Playbacks)
				}
			}
		}
		snap := sample(len(units))
		for i, p := range snap.MediaWindow.Playbacks {
			if *p.WrittenFrames != 16 || *p.Queue.DiscardedVideo != 0 || p.Queue.Queued != 0 || *p.SlowWrites != 0 {
				t.Fatalf("output %d did not resume continuous delivery: %+v", i, p)
			}
		}
		if snap.Playbacks[0].MaxVideoGapMS != 40 || snap.Playbacks[1].MaxVideoGapMS != 1600 {
			t.Fatalf("unexpected longest intervals: %+v", snap.Playbacks)
		}
		fast.session.close()
		slow.session.close()
		synctest.Wait()
		if fanout.Active() {
			t.Fatal("receivers remained subscribed")
		}
		for _, receiver := range []*pipeReceiver{slow, fast} {
			select {
			case <-receiver.done:
			default:
				t.Fatal("receiver still writing after session closure")
			}
		}
	})
	for _, sample := range []struct {
		name string
		ps   []byte
		want []string
	}{{"healthy", continuous, expected}, {"recovered", recovered, expected[playbackGOP:]}} {
		pictures := playbackPictures(t, ff, "mpeg", sample.ps)
		if !slices.Equal(pictures, sample.want) || len(slices.Compact(slices.Clone(pictures))) != len(sample.want) {
			t.Fatalf("%s: %d pictures do not match the moving reference", sample.name, len(pictures))
		}
	}
}

func TestMediaWindowInflightWriteAfterRebind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var history playbackHistory
		original := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 1})
		replacement := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 1})
		receiver := startPipeHistoryReceiver(t, original, "slow", &history, time.Second)
		monitor := status.NewMonitor(time.Now(), 5, nil)
		monitor.EnableMediaWindow()
		sample := func() status.Snapshot {
			synctest.Wait()
			now := time.Now()
			monitor.Record(now, status.Snapshot{Running: true, Playbacks: history.snapshot(now)})
			return monitor.Current()
		}
		sample()
		// One TCP batch is already in flight. It can complete on the old
		// route after the other branch has taken over the same dialog.
		oldFrame := media.PSFrame{Marker: true, Random: true, Codec: media.CodecH264,
			Timestamp90k: 3600, DecodeTime90k: 3600, Payload: bytes.Repeat([]byte{1}, 127)}
		original.Publish(oldFrame)
		if _, err := receiver.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
		if !receiver.session.replaceInput(replacement, status.PlaybackRoute{Filter: "next"}) {
			t.Fatal("failed to replace dialog input")
		}
		crossing := sample().MediaWindow.Playbacks[0]
		if !crossing.PreviousWrite || crossing.Filter != "next" || crossing.WrittenFrames != nil || crossing.SlowWrites != nil {
			t.Fatalf("crossing window reported comparable writes: %+v", crossing)
		}
		time.Sleep(120 * time.Millisecond)
		receiver.expectFrame(t, oldFrame)
		snap := sample()
		call, route := snap.Playbacks[0], snap.MediaWindow.Playbacks[0]
		if call.VideoFrames != 1 || call.TCPSlowWrites != 1 || call.MaxTCPWriteMS != 160 ||
			route.PreviousWrite || *route.WrittenFrames != 0 || *route.SlowWrites != 0 {
			t.Fatalf("old write charged to new branch: %+v, %+v", call, route)
		}
		newFrame := media.PSFrame{Marker: true, Random: true, Codec: media.CodecH264,
			Timestamp90k: 7200, DecodeTime90k: 7200, Payload: bytes.Repeat([]byte{2}, 127)}
		replacement.Publish(newFrame)
		receiver.expectFrame(t, newFrame)
		time.Sleep(40 * time.Millisecond)
		snap = sample()
		call, route = snap.Playbacks[0], snap.MediaWindow.Playbacks[0]
		if call.VideoFrames != 2 || call.TCPSlowWrites != 1 || *route.WrittenFrames != 1 || *route.SlowWrites != 0 {
			t.Fatalf("replacement branch did not resume: %+v, %+v", call, route)
		}
		receiver.session.close()
		synctest.Wait()
		if original.Active() || replacement.Active() {
			t.Fatal("media subscriptions remained active")
		}
	})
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
	call.answer(session.currentInput().QueueMonitor(), status.PlaybackRoute{}, "configured", true)
	switchTo := func(next *media.Fanout) {
		t.Helper()
		if !session.replaceInput(next, status.PlaybackRoute{}) {
			t.Fatal("failed to replace dialog input")
		}
	}
	frame := media.PSFrame{Codec: media.CodecH264, Marker: true, Payload: []byte{1, 2, 3}}
	old.Publish(frame)
	switchTo(first)
	first.Publish(frame)
	if row := history.snapshot(time.Now())[0]; row.Queue != (media.QueueStats{}) || row.MediaEpoch != 1 || row.Stage != "waiting_ack" || old.Active() || first.Active() || session.currentInput().C != nil {
		t.Fatalf("pending ACK accumulated media: %+v", row)
	}
	call.ack(time.Now())
	session.startInput()
	for range 5 {
		first.Publish(frame)
	}
	if row := history.snapshot(time.Now())[0]; row.Queue.QueuedFrames != 2 || row.Queue.PeakFrames != 3 || row.Queue.PeakBytes != 9 || row.Queue.DroppedFrames != 3 || row.MediaEpoch != 1 {
		t.Fatalf("wrong initial branch: %+v", row)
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

func TestPendingMediaActivationDuringRebind(t *testing.T) {
	offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: 9000, PayloadType: 96}
	for _, full := range []bool{false, true} {
		for range 30 {
			old := media.NewLimitedFanout(media.Limits{QueueSize: 1, MaxSessions: 1})
			next := media.NewLimitedFanout(media.Limits{QueueSize: 1, MaxSessions: 1})
			var capacityProbe media.Subscriber
			if full {
				capacityProbe, _ = next.SubscribeUnits(t.Context())
			}
			target := &targetState{fanout: old}
			session, _, err := newOutputSession(t.Context(), "rebind", target, offer, nil, "127.0.0.1", "127.0.0.1", nil)
			if err != nil {
				if full {
					capacityProbe.Stop()
				}
				t.Fatal(err)
			}
			var workers sync.WaitGroup
			var rebound, started bool
			workers.Go(func() { rebound = session.replaceInput(next, status.PlaybackRoute{}) })
			workers.Go(func() { started = session.startInput() })
			workers.Wait()
			if full {
				capacityProbe.Stop()
			}
			sub := session.currentInput()
			if full && (rebound || session.ctx.Err() == nil || session.startInput()) ||
				!full && (!rebound || !started || !sub.BelongsTo(next) || !next.Active() || old.Active()) {
				session.close()
				t.Fatalf("rebind/ACK left media on the wrong route (full=%t, rebound=%t, started=%t)", full, rebound, started)
			}
			session.close()
			for _, candidate := range []*media.Fanout{old, next} {
				probe, ok := candidate.SubscribeUnits(t.Context())
				if !ok || candidate.PSActive() {
					t.Fatal("rebind or cancellation retained PS capacity")
				}
				probe.Stop()
			}
		}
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
	call.answer(session.subscriber.QueueMonitor(), status.PlaybackRoute{}, "configured", true)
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
