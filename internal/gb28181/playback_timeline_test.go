package gb28181

import (
	"bytes"
	"encoding/json"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

func TestPlaybackStatelessInviteOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	defer func() {
		p.cancel()
		p.register(t)
	}()
	waitScheduledTargetState(t, p.manager, "registered")
	target := p.manager.targets[0]
	reject := func(req *sip.Request) {
		t.Helper()
		req.RemoveHeader("CSeq")
		p.send(t, req)
		if res, ok := p.read(t).(*sip.Response); !ok || res.StatusCode != 400 {
			t.Fatal("expected a stateless 400")
		}
	}
	// Use the real UDP receive path with the configured registrar address
	// excluded for this one datagram. Via and all user IDs still match.
	func() {
		target.addressMu.Lock()
		original := target.serverIPs
		target.serverIPs = []net.IP{net.IPv4(192, 0, 2, 1)}
		target.addressMu.Unlock()
		defer func() {
			target.addressMu.Lock()
			target.serverIPs = original
			target.addressMu.Unlock()
		}()
		reject(p.request(sip.INVITE, "not-allowed", "", sip.GenerateBranch(), 1))
	}()
	wrong := p.request(sip.INVITE, "wrong-user", "", sip.GenerateBranch(), 1)
	wrong.Recipient.User = "not-this-gateway"
	reject(wrong)
	reject(p.request(sip.OPTIONS, "method", "", sip.GenerateBranch(), 1))
	if snapshot := p.manager.Snapshot(); len(snapshot.Playbacks) != 0 || snapshot.Sources[0].Targets[0].Invites != 0 {
		t.Fatal("untrusted, unmatched or non-INVITE requests displaced real calls")
	}
	reject(p.request(sip.INVITE, "private-tag", "", sip.GenerateBranch(), 1))
	snap := p.manager.Snapshot()
	if len(snap.Playbacks) != 1 {
		t.Fatalf("stateless rejection produced %d history records", len(snap.Playbacks))
	}
	call, output := snap.Playbacks[0], snap.Sources[0].Targets[0]
	if call.Stage != "rejected" || call.Reason != "identity" || call.SIPStatus != 400 || call.ClosedMS == nil ||
		call.AnswerMS != nil || call.SDPMS != nil || call.ACKMS != nil || call.TargetGeneration != target.generation ||
		output.Invites != 1 || output.Rejected != 1 || output.Accepted != 0 || output.Sessions != 0 || p.fanout.Active() {
		t.Fatalf("bad identity rejection: %+v, %+v", call, output)
	}
	monitor := status.NewMonitor(time.Now(), 5, nil)
	monitor.Record(time.Now(), snap)
	diag := monitor.Diagnostics()
	if len(diag.Playbacks) != 1 || diag.Playbacks[0].Source != "source-1" || diag.Playbacks[0].Target != "target-1" {
		t.Fatal("stateless rejection was lost or did not use report aliases")
	}
	data, err := json.Marshal(diag)
	if err != nil || bytes.Contains(data, []byte("private-tag")) || bytes.Contains(data, []byte("shared-call-id")) ||
		bytes.Contains(data, []byte("127.0.0.1")) {
		t.Fatal("rejected call included private SIP or target details in diagnostics")
	}
}

func TestPlaybackStageAfterRebind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original, replacement := media.NewFanout(2), media.NewFanout(2)
		var history playbackHistory
		peer := startPipeHistoryReceiver(t, original, "shift", &history, time.Second)
		sample := func() status.Playback {
			synctest.Wait()
			return history.snapshot(time.Now())[0]
		}
		publish := func(input *media.Fanout, i int, random bool) media.PSFrame {
			t.Helper()
			stamp := uint32(i * 3600)
			frame := media.PSFrame{Marker: true, Random: random, Timestamp90k: stamp, DecodeTime90k: stamp,
				Payload: bytes.Repeat([]byte{byte(i)}, 127)} // Larger than the receiver's read-ahead buffer.
			if err := input.Publish(frame); err != nil {
				t.Fatal(err)
			}
			return frame
		}
		peer.expectFrame(t, publish(original, 1, true))
		peer.expectFrame(t, publish(original, 2, false))
		inflight := publish(original, 3, false)
		if _, err := peer.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		before := sample()
		if before.Stage != "streaming" || before.VideoFrames != 2 {
			t.Fatalf("expected an active stream, got %+v", before)
		}
		if !peer.session.replaceInput(replacement, status.PlaybackRoute{Filter: "next"}) {
			t.Fatal("rebind failed")
		}
		if row := sample(); row.Stage != "waiting_keyframe" || !row.PreviousWrite || row.RouteVideoFrames != 0 || row.MediaEpoch != 1 {
			t.Errorf("rebound without input: stage=%s previous=%t frames=%d epoch=%d", row.Stage, row.PreviousWrite, row.RouteVideoFrames, row.MediaEpoch)
		}
		time.Sleep(160 * time.Millisecond)
		peer.expectFrame(t, inflight)
		if row := sample(); row.Stage != "waiting_keyframe" || row.PreviousWrite || row.VideoFrames != 3 ||
			row.RouteVideoFrames != 0 || row.TCPSlowWrites != 1 || row.RouteSlowWrites != 0 {
			t.Errorf("retired write advanced the new route: %+v", row)
		}
		publish(replacement, 4, false)
		if row := sample(); row.Stage != "waiting_keyframe" || row.Recoveries != 0 {
			t.Errorf("predicted frame before first IDR: stage=%s recoveries=%d", row.Stage, row.Recoveries)
		}
		peer.expectFrame(t, publish(replacement, 5, true))
		if row := sample(); row.Stage != "first_video" || row.RouteVideoFrames != 1 || row.VideoFrames != 4 ||
			row.FirstVideoMS != before.FirstVideoMS || row.SecondVideoMS != before.SecondVideoMS || row.KeyframeMS != before.KeyframeMS {
			t.Errorf("first write after rebind: %+v", row)
		}
		peer.expectFrame(t, publish(replacement, 6, false))
		if row := sample(); row.Stage != "streaming" || row.RouteVideoFrames != 2 || row.VideoFrames != 5 {
			t.Fatalf("second write after rebind: %+v", row)
		}
		// Interrupt a multi-batch write on the current route. It must not
		// count as a complete video or wait until the next packet to say
		// the sender needs a fresh random-access frame.
		partial := media.PSFrame{Marker: true, Timestamp90k: 7 * 3600, DecodeTime90k: 7 * 3600,
			Payload: bytes.Repeat([]byte{7}, 2*tcpBatchSize)}
		if err := replacement.Publish(partial); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		replacement.Flush()
		expectInFlightTCPBatch(t, peer, partial, 1)
		if row := sample(); row.Stage != "recovering" || row.Recoveries != 1 || row.VideoFrames != 5 ||
			row.RouteVideoFrames != 2 || row.TCPFailure != nil {
			t.Fatalf("interrupted write: %+v", row)
		}
		publish(replacement, 8, false)
		if row := sample(); row.Stage != "recovering" || row.Recoveries != 1 {
			t.Fatalf("interrupted write counted twice: %+v", row)
		}
		peer.expectFrame(t, publish(replacement, 9, true))
		if row := sample(); row.Stage != "streaming" || row.RouteVideoFrames != 3 || row.VideoFrames != 6 || row.Recoveries != 1 {
			t.Fatalf("recovery did not resume the same call: %+v", row)
		}
		peer.session.closeWithReason("bye")
		<-peer.done
		if row := sample(); row.Stage != "closed" || row.Reason != "bye" || row.VideoFrames != 6 || replacement.Active() || original.Active() {
			t.Fatalf("unexpected closed dialog: %+v", row)
		}
	})
}

func TestPlaybackRebindWhileConnecting(t *testing.T) {
	var history playbackHistory
	call := history.begin(nil, time.Now())
	call.sdp(true)
	call.answer(media.QueueMonitor{}, status.PlaybackRoute{}, "configured", true)
	call.replaceQueue(media.QueueMonitor{}, status.PlaybackRoute{Filter: "first"})
	if row := history.snapshot(time.Now())[0]; row.Stage != "waiting_ack" || row.WaitKeyframeMS != nil {
		t.Fatalf("rebind hid pending ACK: %+v", row)
	}
	call.ack(time.Now())
	call.replaceQueue(media.QueueMonitor{}, status.PlaybackRoute{Filter: "second"})
	if row := history.snapshot(time.Now())[0]; row.Stage != "connecting" || row.WaitKeyframeMS != nil {
		t.Fatalf("rebind hid pending TCP dial: %+v", row)
	}
	// The writer may have read the old input's wait mode before replaceQueue.
	call.ready(false)
	if row := history.snapshot(time.Now())[0]; row.Stage != "waiting_keyframe" || row.WaitKeyframeMS == nil || row.ConnectedMS == nil {
		t.Fatalf("writer lost the pending rebind: %+v", row)
	}
}

func TestPlaybackFirstVideoWaitAfterDiscontinuity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		input := media.NewFanout(2)
		var history playbackHistory
		peer := startPipeHistoryReceiver(t, input, "direct", &history, time.Second)
		synctest.Wait()
		if row := history.snapshot(time.Now())[0]; row.Stage != "waiting_video" || row.WaitKeyframeMS != nil {
			t.Fatal("direct stream reported keyframe wait before any discontinuity")
		}
		for range 2 {
			time.Sleep(40 * time.Millisecond)
			if err := input.Publish(media.PSFrame{Marker: true, Discontinuity: true, RecoveryRequired: true, Payload: []byte{1}}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			row := history.snapshot(time.Now())[0]
			if row.Stage != "waiting_keyframe" || row.WaitKeyframeMS == nil || *row.WaitKeyframeMS != 40 || row.Recoveries != 0 {
				t.Fatalf("first frame wait was lost or restarted: %+v", row)
			}
		}
		frame := media.PSFrame{Marker: true, Random: true, Payload: []byte{2}}
		if err := input.Publish(frame); err != nil {
			t.Fatal(err)
		}
		peer.expectFrame(t, frame)
		synctest.Wait()
		row := history.snapshot(time.Now())[0]
		if row.Stage != "first_video" || row.KeyframeMS == nil || *row.KeyframeMS != 80 || row.FirstVideoMS == nil || *row.FirstVideoMS != 80 {
			t.Fatalf("unexpected first picture: %+v", row)
		}
	})
}
