package gb28181

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/pion/rtp"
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
	rtpRecordSize = 2 + 12 + rtpMaxPayload
	tcpBatchSize  = (32 << 10) / rtpRecordSize * rtpRecordSize
)

// Borrow buffers only while sending. Idle sessions retain neither a packet
// nor a full TCP batch, and a large keyframe never grows the pooled buffers.
var (
	rtpPacketBuffers = sync.Pool{New: func() any { return new([rtpRecordSize]byte) }}
	tcpBatchBuffers  = sync.Pool{New: func() any { return new([tcpBatchSize]byte) }}
)

func (w *RTPWriter) Write(timestamp uint32, ps []byte, marker bool) error {
	w.frameWritten = 0
	if len(ps) == 0 {
		return nil
	}
	if w.tcp != nil {
		if err := w.tcp.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		if len(ps) > rtpMaxPayload {
			batch := tcpBatchBuffers.Get().(*[tcpBatchSize]byte)
			defer tcpBatchBuffers.Put(batch)
			return w.writePackets(timestamp, ps, marker, batch[:])
		}
	}
	buf := rtpPacketBuffers.Get().(*[rtpRecordSize]byte)
	defer rtpPacketBuffers.Put(buf)
	return w.writePackets(timestamp, ps, marker, buf[:])
}

func (w *RTPWriter) writePackets(timestamp uint32, ps []byte, marker bool, buf []byte) error {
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
		if w.tcp != nil {
			binary.BigEndian.PutUint16(buf[used:], uint16(n))
			used += n + 2
			if len(buf)-used >= rtpRecordSize && len(ps) > 0 {
				continue
			}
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
