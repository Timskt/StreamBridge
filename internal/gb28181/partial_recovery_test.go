package gb28181

import (
	"bytes"
	"encoding/binary"
	"net"
	"os/exec"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

const tcpBatchPayloadSize = tcpBatchSize / rtpRecordSize * rtpMaxPayload

func TestTCPPartialProgramStreamRecoveryDecodesWithoutReset(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	units, want := playbackSample(t, ff, "320x240", playbackGOP+12)
	// A filler NAL puts the end of the old PES in the second TCP batch.
	filler := bytes.Repeat([]byte{0xff}, 54<<10)
	filler[0], filler[len(filler)-1] = 12, 0x80
	old := units[0]
	old.NALUs = append(slices.Clone(old.NALUs), filler)
	for _, rebind := range []bool{false, true} {
		name := "flush"
		if rebind {
			name = "rebind-during-recovery"
		}
		t.Run(name, func(t *testing.T) {
			got := recoverPartialProgramStream(t, old, units[playbackGOP:], rebind)
			received := playbackPictures(t, ff, "mpeg", got)
			expected := append(want[:1:1], want[playbackGOP:]...)
			if !slices.Equal(received, expected) {
				t.Fatalf("same demuxer decoded %d/%d correct pictures across the transition", len(received), len(expected))
			}
		})
	}
}

func recoverPartialProgramStream(t *testing.T, old media.AccessUnit, recovery []media.AccessUnit, rebind bool) []byte {
	t.Helper()
	fanout := media.NewFanout(1)
	receiver := startPipeHistoryReceiver(t, fanout, "partial", new(playbackHistory), 3*time.Second)
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	publish := func(unit media.AccessUnit) media.PSFrame {
		t.Helper()
		frames, err := mux.Mux(unit)
		if err != nil || len(frames) != 1 {
			t.Fatalf("mux frame: %v", err)
		}
		if err := fanout.Publish(frames[0]); err != nil {
			t.Fatal(err)
		}
		return frames[0]
	}
	truncated := publish(old)
	if _, err := receiver.stream.Peek(2); err != nil {
		t.Fatal(err)
	}
	fanout.Flush()
	if len(truncated.Payload) <= tcpBatchPayloadSize {
		t.Fatal("fixture does not span TCP batches")
	}
	// Feed all received PS bytes to a single continuous demuxer, including
	// the unfinished old PES. Do not discard it at the RTP marker boundary.
	var stream []byte
	for len(stream) < tcpBatchPayloadSize {
		packet := readPlaybackPacket(t, receiver.stream, true)
		if packet.Marker || packet.Timestamp != 0 || packet.SequenceNumber != receiver.seq {
			t.Fatalf("unexpected old RTP fragment: %+v", packet.Header)
		}
		receiver.seq++
		stream = append(stream, packet.Payload...)
	}
	if !bytes.Equal(stream, truncated.Payload[:tcpBatchPayloadSize]) {
		t.Fatal("missing old PS bytes at the receiver")
	}
	pes := bytes.Index(truncated.Payload, []byte{0, 0, 1, 0xe0})
	if pes < 0 {
		t.Fatal("old PS has no video PES")
	}
	wantSealedSize := pes + 6 + int(binary.BigEndian.Uint16(truncated.Payload[pes+4:]))
	if rebind {
		// The next read starts the recovery write and leaves it blocked.
		if _, err := receiver.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		for _, rendition := range []string{"intermediate", "final"} {
			next := media.NewFanout(2)
			rebindPartialPSInput(t, receiver, next, rendition)
			if fanout.Active() || !next.Active() {
				t.Fatal("blocked writer retained old subscriptions")
			}
			fanout = next
			if rendition == "intermediate" {
				// This provisionally selected branch must never reach the wire.
				if err := fanout.Publish(truncated); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for len(stream) < wantSealedSize {
		packet := readPlaybackPacket(t, receiver.stream, true)
		if packet.Marker || packet.Timestamp != 0 || packet.SequenceNumber != receiver.seq ||
			!bytes.Equal(packet.Payload, make([]byte, len(packet.Payload))) {
			t.Fatalf("the old PES was not sealed with zero bytes: %+v", packet.Header)
		}
		receiver.seq++
		stream = append(stream, packet.Payload...)
	}
	if len(stream) != wantSealedSize {
		t.Fatal("socket sent more than the interrupted PS packet")
	}
	if rebind {
		dependent := recovery[1]
		dependent.PTS90k = 1800
		dependent.DTS90k = 1800
		publish(dependent)
	}
	for i, unit := range recovery {
		unit.PTS90k = int64(i+1) * playbackTicks
		unit.DTS90k = unit.PTS90k
		frame := receiver.expectFrame(t, publish(unit))
		if i == 0 && (!bytes.Contains(frame, []byte{0, 0, 1, 0xbb}) ||
			!bytes.Contains(frame, []byte{0, 0, 1, 0xbc}) ||
			!bytes.Contains(frame, []byte{0, 0, 1, 0x67}) ||
			!bytes.Contains(frame, []byte{0, 0, 1, 0x68})) {
			t.Fatal("recovery IDR lacks the PS system header, map, SPS, or PPS")
		}
		stream = append(stream, frame...)
	}
	receiver.session.close()
	select {
	case <-receiver.done:
	case <-time.After(time.Second):
		t.Fatal("TCP writer remained active")
	}
	if fanout.Active() {
		t.Fatal("queue remained subscribed after close")
	}
	if row := receiver.session.playback.snapshot(time.Now(), new(int64)); row.VideoFrames != uint64(len(recovery)) || row.TCPFailure != nil {
		t.Fatalf("recovery counted the abandoned frame or a TCP failure: %+v", row)
	}
	return stream
}

func rebindPartialPSInput(t *testing.T, receiver *pipeReceiver, output *media.Fanout, rendition string) {
	t.Helper()
	done := make(chan bool, 1)
	go func() { done <- receiver.session.replaceInput(output, status.PlaybackRoute{Filter: rendition}) }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("rebind failed")
		}
	case <-time.After(time.Second):
		t.Fatal("rebind waited on blocked recovery write")
	}
}

func TestTCPPartialProgramStreamRecoveryHonorsOriginalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fanout := media.NewFanout(1)
		receiver := startPipeHistoryReceiver(t, fanout, "deadline", new(playbackHistory), 6*time.Second)
		mux, err := media.NewProgramMuxer(media.CodecH264, "")
		if err != nil {
			t.Fatal(err)
		}
		nalu := bytes.Repeat([]byte{0x55}, 110<<10)
		nalu[0] = 0x65
		unit := media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{nalu}}
		if err := mux.MuxAndPublish(unit, fanout); err != nil {
			t.Fatal(err)
		}
		if _, err := receiver.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4500 * time.Millisecond)
		fanout.Flush()
		for offset := 0; offset < tcpBatchPayloadSize; offset += rtpMaxPayload {
			readPlaybackPacket(t, receiver.stream, true)
		}
		if _, err := receiver.stream.Peek(2); err != nil {
			t.Fatal(err)
		}
		next := media.NewFanout(1)
		rebindPartialPSInput(t, receiver, next, "replacement")
		time.Sleep(499 * time.Millisecond)
		if !next.Active() {
			t.Fatal("recovery timed out before its frame deadline")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		select {
		case <-receiver.done:
		default:
			t.Fatal("recovery extended the original deadline")
		}
		row := receiver.session.playback.snapshot(time.Now(), new(int64))
		if fanout.Active() || next.Active() || row.Reason != "tcp_timeout" || row.MaxTCPWriteMS != 5000 || row.VideoFrames != 0 {
			t.Fatalf("stalled recovery did not close and release its queue: %+v", row)
		}
		if failure := row.TCPFailure; failure == nil || failure.WrittenBytes != tcpBatchSize || failure.FrameBytes <= failure.WrittenBytes {
			t.Fatalf("TCP failure attributed recovery bytes to the original frame: %+v", failure)
		}
	})
}

func TestUDPPartialProgramStreamRecoveryAcrossSequenceWrap(t *testing.T) {
	sender, receiver := listenUDPAt(t, 0), listenUDPAt(t, 0)
	defer sender.Close()
	defer receiver.Close()
	if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := mux.Mux(media.AccessUnit{Codec: media.CodecH264, Random: true,
		NALUs: [][]byte{append([]byte{0x65}, bytes.Repeat([]byte{0x55}, 2*rtpMaxPayload)...)}})
	if err != nil || len(first) != 1 {
		t.Fatalf("could not mux first UDP frame: %v", err)
	}
	frame := first[0]
	pes := bytes.Index(frame.Payload, []byte{0, 0, 1, 0xe0})
	if pes < 0 {
		t.Fatal("no video PES")
	}
	end := pes + 6 + int(binary.BigEndian.Uint16(frame.Payload[pes+4:]))
	zeros := end - rtpMaxPayload
	if zeros <= rtpMaxPayload || zeros >= 2*rtpMaxPayload {
		t.Fatalf("bad fixture: %d recovery bytes", zeros)
	}
	writer := NewRTPWriter(sender, receiver.LocalAddr().(*net.UDPAddr), 96, 100000011)
	writer.sequence = 65535
	checks := 0
	if err := writer.write(90000, frame.Payload, true, func() bool { checks++; return checks == 1 }); err != media.ErrPublicationSuperseded {
		t.Fatalf("UDP cutover returned %v", err)
	}
	newFrame := []byte{0x22, 0x33}
	if err := writer.Write(93600, newFrame, true); err != nil {
		t.Fatal(err)
	}
	if writer.sequence != 3 || checks != 2 {
		t.Fatalf("UDP sequence after recovery is %d, guard called %d times", writer.sequence, checks)
	}
	for i, payload := range [][]byte{frame.Payload[:rtpMaxPayload], make([]byte, rtpMaxPayload), make([]byte, zeros-rtpMaxPayload), newFrame} {
		packet := readPlaybackPacket(t, receiver, false)
		timestamp := uint32(90000)
		if i == 3 {
			timestamp = 93600
		}
		if packet.SequenceNumber != uint16(65535+i) || packet.Timestamp != timestamp || packet.SSRC != 100000011 ||
			packet.Marker != (i == 3) || !bytes.Equal(packet.Payload, payload) {
			t.Fatalf("corrupt or stale UDP recovery data in packet %d: %+v", i, packet.Header)
		}
	}
}
