package source

import (
	"sync/atomic"
	"testing"

	"github.com/pion/rtp"
)

func TestInterleavedLoss(t *testing.T) {
	var loss interleavedLoss
	var total atomic.Uint64
	packet := func(ssrc, timestamp uint32, seq uint16, marker bool, want uint64) {
		t.Helper()
		loss.observe(&total, &rtp.Packet{Header: rtp.Header{
			SSRC: ssrc, Timestamp: timestamp, SequenceNumber: seq, Marker: marker,
		}})
		if got := total.Load(); got != want {
			t.Fatalf("SSRC %d timestamp %d packet %d: got %d lost, want %d", ssrc, timestamp, seq, got, want)
		}
	}
	// The marker arrives before its predecessor, across sequence wrap.
	packet(1, 10, 65534, false, 0)
	packet(1, 10, 0, true, 0)
	packet(1, 10, 65535, false, 0)
	packet(1, 10, 65535, false, 0)
	packet(1, 20, 1, false, 0)
	// A duplicate cannot fill another hole. Timestamp change closes the
	// window even without a marker, including when presentation goes back.
	packet(1, 20, 4, false, 0)
	packet(1, 20, 3, false, 0)
	packet(1, 20, 3, false, 0)
	packet(1, 15, 5, true, 1)
	packet(1, 20, 2, false, 1)
	// 70 missing, of which six are immediately outside the window.
	packet(1, 30, 76, false, 7)
	packet(1, 30, 12, false, 7)
	packet(1, 30, 11, false, 7)
	packet(1, 30, 77, false, 7)
	packet(1, 30, 79, true, 9)
	packet(2, 90, 1800, false, 71)
	// Large jumps need a second packet. Ignore one stray packet, then
	// confirm a restart at the exact half-range boundary.
	packet(2, 90, 8000, false, 71)
	packet(2, 90, 1801, false, 71)
	packet(2, 91, 1801+32768, false, 71)
	packet(2, 91, 1802+32768, false, 71)
	packet(2, 91, 1804+32768, true, 71)
	loss.finish(&total)
	loss.finish(&total)
	if got := total.Load(); got != 72 {
		t.Fatalf("disconnect counted %d losses, want 72", got)
	}
}

func TestInterleavedLossWindow(t *testing.T) {
	// Exercise bitmap boundaries with overlapping holes and sparse late
	// packets. Each missing sequence can be counted only once.
	var total atomic.Uint64
	for _, step := range []uint16{1, 2, 31, 63, 64, 65, 66, 128, 2999} {
		var loss interleavedLoss
		total.Store(0)
		for _, seq := range []uint16{0, 3, 3 + step, 3 + step - 1, 1} {
			loss.observe(&total, &rtp.Packet{Header: rtp.Header{SequenceNumber: seq}})
		}
		loss.finish(&total)
		want := uint64(2 + step - 1)
		if step > 1 {
			want--
		}
		if step+2 <= 64 {
			want--
		}
		if got := total.Load(); got != want {
			t.Errorf("step %d: got %d losses, want %d", step, got, want)
		}
	}
}
