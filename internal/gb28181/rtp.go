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
	conn        *net.UDPConn
	tcp         net.Conn
	remote      *net.UDPAddr
	payloadType uint8
	ssrc        uint32
	sequence    uint16
}

func NewRTPWriter(conn *net.UDPConn, remote *net.UDPAddr, payloadType uint8, ssrc uint32) *RTPWriter {
	return &RTPWriter{conn: conn, remote: remote, payloadType: payloadType, ssrc: ssrc}
}

func (w *RTPWriter) Write(timestamp uint32, ps []byte, marker bool) error {
	const maxPayload = 1400
	if len(ps) == 0 {
		return nil
	}
	if w.tcp != nil {
		if err := w.tcp.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
	}
	// Leave room for the RFC 4571 length prefix and the fixed RTP header.
	var buf [2 + 12 + maxPayload]byte
	for offset := 0; offset < len(ps); {
		end := offset + maxPayload
		if end > len(ps) {
			end = len(ps)
		}
		packet := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    w.payloadType,
				SequenceNumber: w.sequence,
				Timestamp:      timestamp,
				SSRC:           w.ssrc,
				Marker:         marker && end == len(ps),
			},
			Payload: ps[offset:end],
		}
		n, err := packet.MarshalTo(buf[2:])
		if err != nil {
			return err
		}
		if w.tcp != nil {
			binary.BigEndian.PutUint16(buf[:2], uint16(n))
			var written int
			written, err = w.tcp.Write(buf[:n+2])
			if err == nil && written != n+2 {
				return io.ErrShortWrite
			}
		} else {
			_, err = w.conn.WriteToUDP(buf[2:n+2], w.remote)
		}
		if err != nil {
			return err
		}
		w.sequence++
		offset = end
	}
	return nil
}
