package media

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
)

func TestPSBufferHeldUntilLastReader(t *testing.T) {
	f := NewFanout(1)
	fast, slow := f.Subscribe(t.Context()), f.Subscribe(t.Context())
	defer fast.Stop()
	defer slow.Stop()
	pending, ok := f.Reserve(t.Context())
	if !ok {
		t.Fatal("reserve pending session")
	}
	defer pending.Stop()
	mux, err := NewProgramMuxer(CodecH265, "")
	if err != nil {
		t.Fatal(err)
	}
	publish := func(id byte) {
		t.Helper()
		nalu := bytes.Repeat([]byte{id}, 90<<10)
		nalu[0], nalu[1] = 0x26, 1
		unit := AccessUnit{Codec: CodecH265, Random: true, NALUs: [][]byte{nalu}}
		if err := mux.MuxAndPublish(unit, f); err != nil {
			t.Fatal(err)
		}
	}
	publish(1)
	held, shared := <-slow.C, <-fast.C
	if held.Unit != nil || shared.Unit != nil {
		t.Fatal("PS queue retained the original access unit")
	}
	if held.buffer == nil || held.buffer != shared.buffer || &held.Payload[0] != &shared.Payload[0] || held.buffer.refs.Load() != 2 {
		t.Fatal("expected exactly two references to one shared PS payload")
	}
	original := bytes.Clone(held.Payload)
	shared.Release()
	for id := byte(2); id <= 20; id++ {
		publish(id)
		frame := <-fast.C
		if frame.buffer == held.buffer || frame.Discontinuity || frame.Payload[len(frame.Payload)-1] != id || len(frame.Payload) != cap(frame.Payload) {
			t.Fatalf("bad fast frame %d", id)
		}
		frame.Release()
	}
	slow.Stop()
	if f.Overflows() != 18 || len(slow.C) != 0 || len(pending.C) != 0 || held.buffer.refs.Load() != 1 || !bytes.Equal(held.Payload, original) {
		t.Fatal("queue eviction or stop damaged an in-flight frame")
	}
	held.Release()
}

type shortPSWriter struct{}

func (shortPSWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestPooledPSWriteAndTimestamp(t *testing.T) {
	mux, err := NewProgramMuxer(CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	f := NewFanout(1)
	sub := f.Subscribe(t.Context())
	defer sub.Stop()
	unit := AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 1<<33 + 4567, DTS90k: 1 << 33}
	if err := mux.MuxAndPublish(unit, f); err != nil {
		t.Fatal(err)
	}
	frame := <-sub.C
	defer frame.Release()
	if pts, ok := f.LastPTS(); !ok || pts != unit.PTS90k {
		t.Fatal("pooled PS lost extended timestamp")
	}
	var written bytes.Buffer
	if err := mux.WriteUnit(&written, unit); err != nil || !bytes.Equal(frame.Payload, written.Bytes()) {
		t.Fatalf("pipe and shared PS differ: %v", err)
	}
	if err := mux.WriteUnit(shortPSWriter{}, unit); err != io.ErrShortWrite {
		t.Fatalf("short write: %v", err)
	}
}

func TestPSBufferReleaseOnDropAndEarlyExit(t *testing.T) {
	pool := newPSBufferPool()
	f := NewFanout(1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sub := f.Subscribe(ctx)
	defer sub.Stop()
	publish := func() *psBuffer {
		data, buf := pool.acquire(200)
		frame := PSFrame{Payload: data[:200], buffer: buf}
		f.Publish(frame)
		frame.Release()
		return buf
	}
	first := publish()
	second := publish()
	if first.refs.Load() != 0 || second.refs.Load() != 1 {
		t.Fatal("overflow did not release exactly the evicted frame")
	}
	for frame := range sub.Frames(ctx) {
		if frame.buffer != second || !frame.RecoveryRequired {
			t.Fatal("lost recovery marker")
		}
		break
	}
	if second.refs.Load() != 0 || len(pool[0]) != 2 {
		t.Fatal("early exit retained the frame")
	}
	last := publish()
	if last != first {
		t.Fatal("idle buffer was not reused")
	}
	cancel()
	sub.Stop()
	if last.refs.Load() != 0 || len(sub.C) != 0 || publish().refs.Load() != 0 {
		t.Fatal("stop or publish with no readers retained a frame")
	}
}

func TestPSBufferBoundedAfterBurst(t *testing.T) {
	pool := newPSBufferPool()
	var idleBytes int
	for i, free := range pool {
		size := 1 << (minPSBufferShift + i)
		var burst []PSFrame
		for range cap(free) + 1 {
			data, buf := pool.acquire(size - 1)
			if cap(data) != size-1 || cap(buf.data) != size {
				t.Fatalf("unexpected capacity for size %d", size-1)
			}
			burst = append(burst, PSFrame{buffer: buf})
		}
		for _, frame := range burst {
			frame.Release()
		}
		if len(free) != cap(free) {
			t.Fatalf("idle capacity not reached for size %d", size)
		}
		idleBytes += len(free) * size
	}
	if idleBytes > 1924<<10 {
		t.Fatalf("idle PS payload budget exceeded: %d bytes", idleBytes)
	}
	const large = 1<<maxPSBufferShift + 1
	data, buf := pool.acquire(large)
	if buf != nil || cap(data) != large {
		t.Fatal("large keyframe grew the pool")
	}
}

func TestPSBufferConcurrentClose(t *testing.T) {
	pool := newPSBufferPool()
	f := NewFanout(4)
	for range 100 {
		ctx, cancel := context.WithCancel(t.Context())
		sub := f.Subscribe(ctx)
		var wg sync.WaitGroup
		wg.Go(func() {
			for frame := range sub.Frames(ctx) {
				if frame.Payload[0] != byte(frame.Timestamp90k) {
					t.Error("buffer overwritten before reader completed")
				}
			}
		})
		publish := func(i int) {
			data, buf := pool.acquire(256)
			frame := PSFrame{Payload: append(data, byte(i)), buffer: buf, Timestamp90k: uint32(i)}
			f.Publish(frame)
			frame.Release()
		}
		for i := range 8 {
			publish(i)
		}
		wg.Go(cancel)
		for i := range 8 {
			publish(8 + i)
		}
		sub.Stop()
		wg.Wait()
		if len(sub.C) != 0 || f.Active() {
			t.Fatal("cancelled reader retained its queue")
		}
	}
}

func BenchmarkPSReplayWrite(b *testing.B) {
	unit := AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{append([]byte{0x65}, make([]byte, 128<<10)...)}}
	for _, name := range []string{"owned", "pooled", "decoder"} {
		b.Run(name, func(b *testing.B) {
			mux, err := NewProgramMuxer(CodecH264, "")
			if err != nil {
				b.Fatal(err)
			}
			decoder, err := NewDecoderMuxer(CodecH264, 1920, 1080)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(unit.NALUs[0])))
			for b.Loop() {
				if name == "decoder" {
					if err := decoder.WriteUnit(io.Discard, unit); err != nil {
						b.Fatal(err)
					}
				} else if name == "pooled" {
					if err := mux.WriteUnit(io.Discard, unit); err != nil {
						b.Fatal(err)
					}
				} else {
					frames, err := mux.Mux(unit)
					if err != nil {
						b.Fatal(err)
					}
					for _, frame := range frames {
						if _, err := io.Discard.Write(frame.Payload); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
		})
	}
}
