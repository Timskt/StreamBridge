package gb28181

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type PortAllocator struct {
	mu        sync.Mutex
	min       int
	max       int
	allocated map[int]struct{}
	next      int
}

func NewPortAllocator(minimum, maximum int) *PortAllocator {
	return &PortAllocator{min: minimum, max: maximum, allocated: make(map[int]struct{}), next: minimum}
}

func (a *PortAllocator) Allocate() (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	count := a.max - a.min + 1
	for i := 0; i < count; i++ {
		port := a.min + ((a.next - a.min + i) % count)
		if _, used := a.allocated[port]; used {
			continue
		}
		a.allocated[port] = struct{}{}
		a.next = port + 1
		if a.next > a.max {
			a.next = a.min
		}
		return port, nil
	}
	return 0, fmt.Errorf("no RTP port available in %d-%d", a.min, a.max)
}

func (a *PortAllocator) Release(port int) {
	a.mu.Lock()
	delete(a.allocated, port)
	a.mu.Unlock()
}

type RTPWriter struct {
	conn         *net.UDPConn
	tcp          net.Conn
	remote       *net.UDPAddr
	payloadType  uint8
	ssrc         uint32
	sequence     uint16
	frameWritten int // RFC 4571 bytes, owned by the single session writer
}

func NewRTPWriter(conn *net.UDPConn, remote *net.UDPAddr, payloadType uint8, ssrc uint32) *RTPWriter {
	return &RTPWriter{conn: conn, remote: remote, payloadType: payloadType, ssrc: ssrc}
}

const (
	rtpMaxPayload = 1400
	// RFC 4571 length, fixed RTP header and one full payload.
	rtpRecordHeaderSize = 2 + 12
	rtpRecordSize       = rtpRecordHeaderSize + rtpMaxPayload
	tcpBatchSize        = (32 << 10) / rtpRecordSize * rtpRecordSize
)

// Borrow buffers only while sending. Idle sessions retain neither a packet
// nor a full TCP batch, and a large keyframe never grows the pooled buffers.
var (
	rtpPacketBuffers = sync.Pool{New: func() any { return new([rtpRecordSize]byte) }}
	tcpBatchBuffers  = sync.Pool{New: func() any { return new([tcpBatchSize]byte) }}
	psRecoveryZeros  [0xffff]byte // at most one unfinished PES payload
)

func (w *RTPWriter) Write(timestamp uint32, ps []byte, marker bool) error {
	return w.write(timestamp, ps, marker, nil)
}

func (w *RTPWriter) write(timestamp uint32, ps []byte, marker bool, current func() bool) error {
	return w.writeWithOffset(timestamp, ps, marker, 0, current)
}

func (w *RTPWriter) writeWithOffset(timestamp uint32, ps []byte, marker bool, offset int64, current func() bool) error {
	w.frameWritten = 0
	if len(ps) == 0 {
		return nil
	}
	var clocks *media.PSClockShift
	if offset%(1<<33) != 0 {
		shift, err := media.NewPSClockShift(ps, offset)
		if err != nil {
			return err
		}
		clocks = &shift
		timestamp += uint32(offset)
	}
	if w.tcp != nil {
		if err := w.tcp.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		if len(ps) > rtpMaxPayload {
			batch := tcpBatchBuffers.Get().(*[tcpBatchSize]byte)
			defer tcpBatchBuffers.Put(batch)
			return w.writePackets(timestamp, ps, marker, batch[:], current, clocks)
		}
	}
	buf := rtpPacketBuffers.Get().(*[rtpRecordSize]byte)
	defer rtpPacketBuffers.Put(buf)
	return w.writePackets(timestamp, ps, marker, buf[:], current, clocks)
}

func (w *RTPWriter) writePackets(timestamp uint32, payload []byte, marker bool, buf []byte, current func() bool, clocks *media.PSClockShift) error {
	ps, firstSequence := payload, w.sequence
	packet := rtp.Packet{Header: rtp.Header{
		Version:        2,
		PayloadType:    w.payloadType,
		SequenceNumber: w.sequence,
		Timestamp:      timestamp,
		SSRC:           w.ssrc,
	}}
	used := 0
	for len(ps) > 0 {
		size := min(len(ps), rtpMaxPayload)
		packet.Payload, ps = ps[:size], ps[size:]
		packet.Marker = marker && len(ps) == 0
		n, err := packet.MarshalTo(buf[used+2:])
		if err != nil {
			return err
		}
		packet.SequenceNumber++
		end := used + n + 2
		if w.tcp != nil {
			binary.BigEndian.PutUint16(buf[used:], uint16(n))
			used = end
			if len(buf)-used >= rtpRecordSize && len(ps) > 0 {
				continue
			}
		}
		// A switch can happen while the previous write is blocked.
		if current != nil && !current() {
			// Previous complete RTP records have full payloads. A demuxer
			// consuming the PS as a byte stream would otherwise read the
			// new IDR as the continuation of the truncated packet.
			sent := int(w.sequence-firstSequence) * rtpMaxPayload
			if err := w.sealInterruptedPS(timestamp, payload, sent, buf, clocks); err != nil {
				return err
			}
			return media.ErrPublicationSuperseded
		}
		// Advance only after the generation check. If a write is abandoned
		// mid-PES, the recovery header still needs the original clock cursor.
		if clocks != nil {
			for start := 0; start < end; start += rtpRecordSize {
				body := buf[start+rtpRecordHeaderSize : min(start+rtpRecordSize, end)]
				if err := clocks.Apply(body); err != nil {
					return err
				}
			}
		}
		if w.tcp != nil {
			err = w.writeTCPBatch(buf[:used])
			used = 0
		} else {
			_, err = w.conn.WriteToUDP(buf[2:n+2], w.remote)
		}
		if err != nil {
			return err
		}
		w.sequence = packet.SequenceNumber
	}
	return nil
}

func (w *RTPWriter) sealInterruptedPS(timestamp uint32, payload []byte, sent int, buf []byte, clocks *media.PSClockShift) error {
	header, zeros := media.SealInterruptedPS(payload, sent)
	if len(header) == 0 && zeros == 0 {
		return nil
	}
	// TCP diagnostics report progress on the original frame. The recovery
	// records count towards the RTP sequence but not that frame's progress.
	frameWritten := w.frameWritten
	defer func() { w.frameWritten = frameWritten }()
	// The head of this packet has already reached the receiver. Finish its
	// structure even through another rendition change, using the existing
	// socket deadline. No old elementary data or RTP frame marker follows.
	if len(header) != 0 {
		if err := w.writePackets(timestamp, header, false, buf, nil, clocks); err != nil {
			return err
		}
	}
	return w.writePackets(timestamp, psRecoveryZeros[:zeros], false, buf, nil, nil)
}

func (w *RTPWriter) writeTCPBatch(batch []byte) error {
	written, err := w.tcp.Write(batch)
	w.frameWritten += written
	if written == len(batch) && err == nil {
		return nil
	}
	// All records preceding the failed one are full-sized. Even if Write
	// returned every byte with an error, don't count the final record.
	w.sequence += uint16(min(written, len(batch)-1) / rtpRecordSize)
	if err == nil {
		return io.ErrShortWrite
	}
	return err
}
