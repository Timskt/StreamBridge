package gb28181

import (
	"fmt"
	"io"
	"net"
	"testing"
)

type countingTCPConn struct {
	net.Conn
	writes int
}

func (c *countingTCPConn) Write(data []byte) (int, error) {
	c.writes++
	return c.Conn.Write(data)
}

// Measure one PS frame per operation, including socket writes on loopback.
// The small, medium and large payloads represent audio, video and keyframes.
func BenchmarkRTPWriter(b *testing.B) {
	loopback := net.IPv4(127, 0, 0, 1)
	for _, size := range []int{256, 16 << 10, 128 << 10} {
		b.Run(fmt.Sprintf("TCP/%d", size), func(b *testing.B) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: loopback})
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
			conn := &countingTCPConn{Conn: sender}
			writer := &RTPWriter{tcp: conn, payloadType: 96, ssrc: 100000011}
			benchmarkRTPWrite(b, writer, receiver, size)
			b.ReportMetric(float64(conn.writes)/float64(b.N), "writes/op")
		})
		b.Run(fmt.Sprintf("UDP/%d", size), func(b *testing.B) {
			sender, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback})
			if err != nil {
				b.Fatal(err)
			}
			defer sender.Close()
			receiver, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback})
			if err != nil {
				b.Fatal(err)
			}
			writer := NewRTPWriter(sender, receiver.LocalAddr().(*net.UDPAddr), 96, 100000011)
			benchmarkRTPWrite(b, writer, receiver, size)
		})
	}
}

func benchmarkRTPWrite(b *testing.B, writer *RTPWriter, receiver net.Conn, size int) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, receiver)
	}()
	defer func() {
		receiver.Close()
		<-done
	}()
	frame := make([]byte, size)
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		if err := writer.Write(90000, frame, true); err != nil {
			b.Fatal(err)
		}
	}
}
