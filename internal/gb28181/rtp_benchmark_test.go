package gb28181

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"streambridge/internal/media"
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
	benchmarkRTPWriter(b, false)
}

func BenchmarkRTPWriterGuarded(b *testing.B) {
	benchmarkRTPWriter(b, true)
}

// Isolate the cost of sending the same muxed frame to two TCP consumers.
// Only the second consumer needs clock realignment after a rendition switch.
// Keep both references live as a slow receiver would, without timing the OS.
func BenchmarkSharedTCPFrame(b *testing.B) {
	for _, size := range []int{16, 384, 768} {
		for _, shifted := range []bool{false, true} {
			name := fmt.Sprintf("%dKiB/shift=%t", size, shifted)
			b.Run(name, func(b *testing.B) {
				mux, err := media.NewProgramMuxer(media.CodecH264, "")
				if err != nil {
					b.Fatal(err)
				}
				fanout := media.NewFanout(1)
				var sessions [2]outputSession
				for i := range sessions {
					s := &sessions[i]
					s.ctx = b.Context()
					s.target = &targetState{fanout: fanout}
					s.subscriber = fanout.Subscribe(s.ctx)
					defer s.subscriber.Stop()
					s.writer = &RTPWriter{tcp: &rtpTestConn{write: io.Discard.Write}, payloadType: 96, ssrc: uint32(i + 1)}
				}
				if shifted {
					sessions[1].clockOffset = 90090
				}
				nalu := make([]byte, size<<10)
				nalu[0] = 0x65
				unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, Random: true}
				if err := mux.MuxAndPublish(unit, fanout); err != nil {
					b.Fatal(err)
				}
				frames := [2]media.PSFrame{<-sessions[0].subscriber.C, <-sessions[1].subscriber.C}
				defer frames[0].Release()
				defer frames[1].Release()
				b.SetBytes(2 * int64(len(frames[0].Payload)))
				b.ReportAllocs()
				for b.Loop() {
					for i := range sessions {
						s := &sessions[i]
						if err := s.writeInputFrame(s.subscriber, frames[i]); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func benchmarkRTPWriter(b *testing.B, guarded bool) {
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
			benchmarkRTPWrite(b, writer, receiver, size, guarded)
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
			benchmarkRTPWrite(b, writer, receiver, size, guarded)
		})
	}
}

func benchmarkRTPWrite(b *testing.B, writer *RTPWriter, receiver net.Conn, size int, guarded bool) {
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
	var current func() bool
	if guarded {
		ctx, cancel := context.WithCancel(b.Context())
		defer cancel()
		input := media.NewFanout(1)
		sub := input.Subscribe(ctx)
		defer sub.Stop()
		var binding atomic.Uint64
		guard := sub.PublicationGuard(ctx, media.PSFrame{})
		current = func() bool { return binding.Load() == 0 && guard.Current() }
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		if err := writer.write(90000, frame, true, current); err != nil {
			b.Fatal(err)
		}
	}
}
