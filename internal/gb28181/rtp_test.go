package gb28181

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pion/rtp"

	"streambridge/internal/media"
)

func TestPortAllocator(t *testing.T) {
	allocator := NewPortAllocator(30000, 30001)
	first, err := allocator.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	second, err := allocator.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("allocated the same RTP port twice")
	}
	if _, err := allocator.Allocate(); err == nil {
		t.Fatal("expected allocator exhaustion")
	}
	allocator.Release(first)
	if _, err := allocator.Allocate(); err != nil {
		t.Fatal(err)
	}
}

type rtpTestConn struct {
	net.Conn
	write       func([]byte) (int, error)
	writes      int
	deadlines   int
	deadline    time.Time
	deadlineErr error
}

func (c *rtpTestConn) Write(data []byte) (int, error) {
	c.writes++
	return c.write(data)
}

func (c *rtpTestConn) SetWriteDeadline(deadline time.Time) error {
	c.deadlines++
	c.deadline = deadline
	return c.deadlineErr
}

func checkRTPPacket(t *testing.T, data, payload []byte, seq uint16, marker bool) {
	t.Helper()
	var packet rtp.Packet
	if err := packet.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	if packet.Version != 2 || packet.PayloadType != 96 || packet.SSRC != 100000011 || packet.Timestamp != 90000 || packet.SequenceNumber != seq || packet.Marker != marker {
		t.Fatalf("unexpected RTP header for sequence %d: %+v", seq, packet.Header)
	}
	if len(data) != 12+len(payload) || !bytes.Equal(packet.Payload, payload) {
		t.Fatalf("unexpected RTP size or payload for sequence %d", seq)
	}
}

func TestRTPWriterTCPFraming(t *testing.T) {
	var wire bytes.Buffer
	conn := &rtpTestConn{write: wire.Write}
	seq := uint16(65534)
	writer := &RTPWriter{tcp: conn, payloadType: 96, ssrc: 100000011, sequence: seq}
	if err := writer.Write(90000, nil, true); err != nil || conn.deadlines != 0 || conn.writes != 0 {
		t.Fatalf("empty payload touched the socket or returned %v", err)
	}
	const batchPayload = tcpBatchSize / rtpRecordSize * 1400
	for _, frame := range []struct {
		size   int
		marker bool
		writes int
	}{
		{1400, true, 1},
		{1401, false, 1},
		{batchPayload, true, 1},
		{batchPayload + 1, true, 2},
		{2*batchPayload + 5, true, 3},
		{256, false, 1},
	} {
		ps := make([]byte, frame.size)
		for i := range ps {
			ps[i] = byte(i)
		}
		conn.deadlines, conn.writes = 0, 0
		start := time.Now()
		if err := writer.Write(90000, ps, frame.marker); err != nil {
			t.Fatal(err)
		}
		if conn.deadlines != 1 || conn.deadline.Before(start.Add(5*time.Second)) || conn.deadline.After(time.Now().Add(5*time.Second)) {
			t.Fatal("expected one five-second deadline for the whole frame")
		}
		if conn.writes != frame.writes {
			t.Fatalf("%d-byte frame took %d writes, want %d", frame.size, conn.writes, frame.writes)
		}
		for len(ps) > 0 {
			size := min(len(ps), 1400)
			prefix := wire.Next(2)
			if len(prefix) != 2 || int(binary.BigEndian.Uint16(prefix)) != 12+size {
				t.Fatalf("bad RFC 4571 length at sequence %d", seq)
			}
			checkRTPPacket(t, wire.Next(12+size), ps[:size], seq, frame.marker && size == len(ps))
			seq++
			ps = ps[size:]
		}
		if wire.Len() != 0 || writer.sequence != seq {
			t.Fatalf("extra wire bytes or incorrect sequence after %d-byte frame", frame.size)
		}
	}
}

// End a datagram or TCP batch partway through either PTS or DTS. The next
// generation is private: complete the shifted header, then send only zeros
// for the rest of this PES and no marker or subsequent old packet.
func TestRTPWriterShiftedRecoveryAtClockBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		boundary int
		cut      int
	}{{"UDP-PTS", rtpMaxPayload, 2}, {"TCP-DTS", tcpBatchPayloadSize, 7}} {
		t.Run(tc.name, func(t *testing.T) {
			mux, err := media.NewProgramMuxer(media.CodecH264, "")
			if err != nil {
				t.Fatal(err)
			}
			makePack := func(n int, dts int64) []byte {
				nalu := bytes.Repeat([]byte{0x55}, n)
				nalu[0] = 0x65
				frames, err := mux.Mux(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu},
					PTS90k: dts + 3600, DTS90k: dts, Random: true})
				if err != nil || len(frames) != 1 {
					t.Fatalf("mux: %v", err)
				}
				return frames[0].Payload
			}
			const naluSize = 64
			probe := makePack(naluSize, 0)
			pes := bytes.Index(probe, []byte{0, 0, 1, 0xe0})
			if pes < 0 {
				t.Fatal("missing video PES")
			}
			// The second pack's PTS starts 9 bytes into its PES.
			prefix := tc.boundary - tc.cut - (pes + 9)
			makeFrame := func(dts int64) []byte {
				frame := makePack(prefix-(len(probe)-naluSize), dts)
				frame = append(frame, makePack(naluSize, dts)...)
				return frame
			}
			dts := int64(1<<33 - 9000)
			const offset = 18000
			original := makeFrame(dts)
			want := makeFrame(dts + offset)
			clear(want[tc.boundary+10-tc.cut:])
			original = append(original, makePack(naluSize, dts+offset)...)
			saved := bytes.Clone(original)

			var wire bytes.Buffer
			tcp := tc.boundary == tcpBatchPayloadSize
			var receiver io.Reader = &wire
			writer := &RTPWriter{tcp: &rtpTestConn{write: wire.Write}, payloadType: 96, ssrc: 100000011}
			if !tcp {
				sender, peer := listenUDPAt(t, 0), listenUDPAt(t, 0)
				defer sender.Close()
				defer peer.Close()
				if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				receiver = peer
				writer = NewRTPWriter(sender, peer.LocalAddr().(*net.UDPAddr), 96, 100000011)
			}
			seq := uint16(65535)
			writer.sequence = seq
			current := func() bool { return writer.sequence == 65535 }
			err = writer.writeWithOffset(uint32(dts+3600), original, true, offset, current)
			if err != media.ErrPublicationSuperseded || !bytes.Equal(saved, original) {
				t.Fatalf("cutover: %v or mutated source", err)
			}
			if tcp && writer.frameWritten != tcpBatchSize {
				t.Fatalf("recovery bytes included in TCP frame progress: %d", writer.frameWritten)
			}
			for len(want) > 0 {
				packet := readPlaybackPacket(t, receiver, tcp)
				n := len(packet.Payload)
				if packet.Timestamp != uint32(dts+offset+3600) || packet.SequenceNumber != seq || packet.Marker ||
					n == 0 || n > len(want) || !bytes.Equal(packet.Payload, want[:n]) {
					t.Fatalf("bad shifted recovery record %d, %d bytes remaining", seq, len(want))
				}
				seq++
				want = want[n:]
			}
			if seq != writer.sequence || wire.Len() != 0 {
				t.Fatal("old media sent after completing interrupted PES")
			}
		})
	}
}

func TestRTPWriterShiftedRejectsMalformedTailBeforeSend(t *testing.T) {
	mux, err := media.NewProgramMuxer(media.CodecH265, "")
	if err != nil {
		t.Fatal(err)
	}
	nalu := bytes.Repeat([]byte{0x26, 1}, 300<<10)
	frames, err := mux.Mux(media.AccessUnit{Codec: media.CodecH265, NALUs: [][]byte{nalu}, Random: true})
	if err != nil || len(frames) != 1 {
		t.Fatalf("mux: %v", err)
	}
	conn := &rtpTestConn{write: io.Discard.Write}
	writer := &RTPWriter{tcp: conn, payloadType: 96}
	payload := frames[0].Payload
	if err := writer.writeWithOffset(0, payload[:len(payload)-1], true, 90, nil); err == nil || conn.writes != 0 || conn.deadlines != 0 {
		t.Fatal("accepted a partial last PES or attempted a network write")
	}
}

func TestRTPWriterTCPWriteErrors(t *testing.T) {
	conn := &rtpTestConn{deadlineErr: net.ErrClosed}
	writer := &RTPWriter{tcp: conn, payloadType: 96, ssrc: 100000011}
	ps := make([]byte, 64*1400)
	if err := writer.Write(90000, ps, true); err != net.ErrClosed || conn.writes != 0 {
		t.Fatalf("unexpected write after deadline error: %v", err)
	}
	conn.deadlineErr = nil
	const recordSize = 2 + 12 + 1400
	for _, tc := range []struct {
		limit int
		err   error
		want  error
	}{
		{0, nil, io.ErrShortWrite},
		{recordSize - 1, net.ErrClosed, net.ErrClosed},
		{2 * recordSize, nil, io.ErrShortWrite},
		{40*recordSize + 3, net.ErrClosed, net.ErrClosed},
	} {
		remaining := tc.limit
		conn.write = func(data []byte) (int, error) {
			if len(data) > remaining {
				return remaining, tc.err
			}
			remaining -= len(data)
			return len(data), nil
		}
		writer.sequence = 65534
		if err := writer.Write(90000, ps, true); err != tc.want {
			t.Fatalf("after %d bytes got %v, want %v", tc.limit, err, tc.want)
		}
		if writer.frameWritten != tc.limit {
			t.Fatalf("failed frame reported %d of %d bytes", writer.frameWritten, tc.limit)
		}
		if want := uint16(65534 + tc.limit/recordSize); writer.sequence != want {
			t.Fatalf("after %d bytes got sequence %d, want %d", tc.limit, writer.sequence, want)
		}
	}
	conn.write = func(data []byte) (int, error) { return len(data), net.ErrClosed }
	writer.sequence = 0
	if err := writer.Write(90000, ps[:2800], true); err != net.ErrClosed || writer.sequence != 1 {
		t.Fatalf("full write with error got sequence %d and error %v", writer.sequence, err)
	}
}

func TestRTPWriterUDPDatagrams(t *testing.T) {
	sender := listenUDPAt(t, 0)
	defer sender.Close()
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	writer := NewRTPWriter(sender, receiver.LocalAddr().(*net.UDPAddr), 96, 100000011)
	ps := bytes.Repeat([]byte{1, 2, 3}, 934)
	if err := writer.Write(90000, ps, true); err != nil {
		t.Fatal(err)
	}
	if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	for seq := uint16(0); len(ps) > 0; seq++ {
		n, err := receiver.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		size := min(len(ps), 1400)
		checkRTPPacket(t, buf[:n], ps[:size], seq, size == len(ps))
		ps = ps[size:]
	}
}

func TestRTPWriterStopsSubmittingUDPAfterFlush(t *testing.T) {
	sender, receiver := listenUDPAt(t, 0), listenUDPAt(t, 0)
	t.Cleanup(func() { sender.Close(); receiver.Close() })
	writer := NewRTPWriter(sender, receiver.LocalAddr().(*net.UDPAddr), 96, 100000011)
	writer.sequence = 65535
	fanout := media.NewFanout(1)
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	first := media.PSFrame{Payload: bytes.Repeat([]byte{0x11}, 3*rtpMaxPayload), Marker: true}
	if err := fanout.Publish(first); err != nil {
		t.Fatal(err)
	}
	frame := <-sub.C
	defer frame.Release()
	guard := sub.PublicationGuard(t.Context(), frame)
	checks := 0
	err := writer.write(90000, frame.Payload, frame.Marker, func() bool {
		checks++
		if checks == 2 {
			fanout.Flush()
		}
		return guard.Current()
	})
	if err != media.ErrPublicationSuperseded || writer.sequence != 0 || checks != 2 {
		t.Fatalf("flush followed %d writes (next RTP sequence %d): %v", checks-1, writer.sequence, err)
	}
	newFrame := []byte{0x22, 0x33}
	if err := writer.Write(90000, newFrame, true); err != nil {
		t.Fatal(err)
	}
	if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var buf [1500]byte
	for i, payload := range [][]byte{first.Payload[:rtpMaxPayload], newFrame} {
		n, err := receiver.Read(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		checkRTPPacket(t, buf[:n], payload, uint16(65535+i), i == 1)
	}
}
