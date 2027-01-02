package source

import (
	"math/bits"
	"sync/atomic"

	"github.com/pion/rtp"
)

// gortsplib delivers UDP packets after reordering. Only a forward gap in
// this sender's sequence space measures lost packets. A different SSRC or
// a backward restart also invalidates video, but cannot quantify a loss.
type rtpSequence struct {
	ssrc    uint32
	next    uint16
	started bool
}

func (s *rtpSequence) observe(pkt *rtp.Packet) (gap bool, lost uint16) {
	if s.started {
		gap = s.ssrc != pkt.SSRC || s.next != pkt.SequenceNumber
		if s.ssrc == pkt.SSRC && int16(pkt.SequenceNumber-s.next) > 0 {
			lost = pkt.SequenceNumber - s.next
		}
	}
	s.started, s.ssrc, s.next = true, pkt.SSRC, pkt.SequenceNumber+1
	return gap, lost
}

// interleavedLoss tracks one TCP track under mediaMu. The low bit represents
// high-1. Keep only sequence gaps, never the packets or their payloads. A late
// fragment may close a gap even if the marker arrived first. This counter is
// independent of rtpSequence, which still rejects a broken decode chain.
type interleavedLoss struct {
	missing   uint64
	ssrc      uint32
	timestamp uint32
	high      uint16
	restart   uint16
	started   bool
	jumped    bool
}

// observe reports whether pkt starts or advances the accepted sequence.
// A late packet can close a gap without advancing the playback clock.
func (l *interleavedLoss) observe(total *atomic.Uint64, pkt *rtp.Packet) bool {
	seq := pkt.SequenceNumber
	if !l.started || l.ssrc != pkt.SSRC {
		l.finish(total)
		*l = interleavedLoss{started: true, ssrc: pkt.SSRC, high: seq, timestamp: pkt.Timestamp}
		return true
	}
	delta := int(int16(seq - l.high))
	if delta <= 0 && delta >= -64 {
		if delta < 0 {
			l.missing &^= uint64(1) << (-delta - 1)
		}
		return false
	}
	// As in RFC 3550 A.1, require a second consecutive packet before
	// accepting an implausible jump as a new sequence origin.
	const maxDropout = 3000
	if delta >= maxDropout || delta < -64 {
		if !l.jumped || seq != l.restart {
			l.jumped, l.restart = true, seq+1
			return false
		}
		l.finish(total)
		l.high, l.timestamp, l.jumped = seq, pkt.Timestamp, false
		return true
	}
	if l.timestamp != pkt.Timestamp {
		l.finish(total)
	}
	l.high, l.timestamp, l.jumped = seq, pkt.Timestamp, false
	if l.missing == 0 && delta == 1 {
		return true
	}
	// Count gaps pushed out of the bitmap and any new ones too old to fit.
	fallen := bits.OnesCount64(l.missing>>max(64-delta, 0)) + max(delta-1-64, 0)
	if fallen != 0 {
		total.Add(uint64(fallen))
	}
	l.missing = l.missing<<delta | (uint64(1)<<(delta-1) - 1)
	return true
}

func (l *interleavedLoss) finish(total *atomic.Uint64) {
	if l.missing != 0 {
		total.Add(uint64(bits.OnesCount64(l.missing)))
		l.missing = 0
	}
}
