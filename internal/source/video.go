package source

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type videoTrack struct {
	codec        media.Codec
	format       format.Format
	randomAccess func([][]byte) bool
	params       [][]byte
	packetPTS    int64
	packetBytes  int
	packetSlack  uint32
	packetSeen   bool
	largeRTP     bool
	dropPTS      int64
	dropping     bool
	decoder      interface {
		Decode(*rtp.Packet) ([][]byte, error)
	}
	dts interface {
		Initialize()
		Extract([][]byte, int64) (int64, error)
	}
	reordered bool
	lastDTS   int64
}

// videoBoundary holds at most the last unmarked, NAL-ending packet. Giving
// gortsplib the next timestamp before finishing this one can leave it one
// picture behind permanently, even when the sender resumes using markers.
type videoBoundary struct {
	pending    rtp.Packet
	pts        int64
	timestamp  uint32
	fragmented bool
}

// Only FU packets can span several RTP packets. Leave all reassembly and
// payload validation to gortsplib, including its support for single-FU AVC.
func nalBounds(codec media.Codec, payload []byte) (start, end bool) {
	var flags byte
	if codec == media.CodecH265 {
		if len(payload) < 3 || h265.NALUType(payload[0]>>1&63) != h265.NALUType_FragmentationUnit {
			return true, true
		}
		flags = payload[2]
	} else {
		if len(payload) < 2 || h264.NALUType(payload[0]&31) != h264.NALUTypeFUA {
			return true, true
		}
		flags = payload[1]
	}
	return flags&0x80 != 0, flags&0x40 != 0
}

func (b *videoBoundary) interrupted(pkt *rtp.Packet, start bool) bool {
	return b.fragmented && (start || b.timestamp != pkt.Timestamp)
}

func (b *videoBoundary) push(pkt *rtp.Packet, pts int64, end bool, consume func(*rtp.Packet, int64)) {
	if b.pending.Payload != nil {
		b.pending.Marker = b.pts != pts
		consume(&b.pending, b.pts)
		b.pending.Payload = nil
	}
	b.pts, b.timestamp = pts, pkt.Timestamp
	b.fragmented = !end
	if pkt.Marker || b.fragmented || len(pkt.Payload) == 0 {
		consume(pkt, pts)
		return
	}
	// gortsplib gives each packet its own immutable payload. Copy only the
	// fields used by the decoder so the caller's marker is never modified.
	b.pending.SequenceNumber = pkt.SequenceNumber
	b.pending.Timestamp = pkt.Timestamp
	b.pending.Payload = pkt.Payload
}

const (
	packetizedAccessUnitAllowance = 64 << 10
	maxRetainedRTPBytes           = 512 << 10
)

var errAccessUnitTooLarge = errors.New("RTSP video access unit exceeds 8 MiB")

func (v *videoTrack) reset() error {
	// Initialize alone does not discard queued fragments or prior DTS state.
	v.largeRTP = false
	v.lastDTS, v.reordered = 0, false
	v.packetPTS, v.packetBytes, v.packetSlack, v.packetSeen = 0, 0, 0, false
	if err := v.resetDepacketizer(); err != nil {
		return err
	}
	if v.codec == media.CodecH265 {
		v.dts = &h265.DTSExtractor{}
	} else {
		v.dts = &h264.DTSExtractor{}
	}
	v.dts.Initialize()
	return nil
}

func (v *videoTrack) resetDepacketizer() error {
	var err error
	switch f := v.format.(type) {
	case *format.H264:
		v.decoder, err = f.CreateDecoder()
	case *format.H265:
		v.decoder, err = f.CreateDecoder()
	default:
		return fmt.Errorf("unsupported video format %T", f)
	}
	return err
}

func (v *videoTrack) decode(pkt *rtp.Packet, pts int64, starting bool) (media.AccessUnit, error) {
	var unit media.AccessUnit
	if err := v.accountPacket(pts, len(pkt.Payload)); err != nil {
		return unit, err
	}
	// UDP receives one MTU-sized buffer per packet. Short FU payloads
	// retain the unused tail too. Only account that capacity for decoder
	// retirement, never toward the 8 MiB wire or elementary-stream limit.
	if cap(pkt.Payload) > len(pkt.Payload) && v.packetSlack <= maxRetainedRTPBytes {
		start, end := nalBounds(v.codec, pkt.Payload)
		if !start || !end {
			v.packetSlack += uint32(cap(pkt.Payload) - len(pkt.Payload))
		}
	}
	au, err := v.decoder.Decode(pkt)
	switch err {
	case rtph264.ErrNonStartingPacketAndNoPrevious, rtph265.ErrNonStartingPacketAndNoPrevious:
		// A fresh depacketizer after a complete burst must still report a
		// missing FU start on a live track. Ignore only a mid-AU join.
		if !starting {
			v.decoder = nil
			return unit, err
		}
		return unit, nil
	case rtph264.ErrMorePacketsNeeded, rtph265.ErrMorePacketsNeeded:
		if pkt.Marker {
			if _, end := nalBounds(v.codec, pkt.Payload); !end {
				v.decoder = nil
				return unit, errors.New("RTP marker inside unfinished video fragment")
			}
		}
		return unit, nil
	case nil:
	default:
		// gortsplib can reject one fragmented NALU or the accumulated AU
		// before accountPacket exhausts its RTP header allowance. It has no
		// exported error for either limit. Quarantine the rest of this AU
		// just as we do for a limit detected after depacketization.
		message := err.Error()
		if strings.HasPrefix(message, "NALU size (") || strings.HasPrefix(message, "access unit size (") {
			return unit, v.rejectOversized(pts)
		}
		v.decoder = nil
		return unit, err
	}
	if len(au) != 0 && (media.AccessUnit{Codec: v.codec, NALUs: au}).Size() > media.MaxAccessUnitSize {
		return unit, v.rejectOversized(pts)
	}
	// gortsplib resets the fragment slice length, retaining the old RTP
	// payloads in its backing array. Retire it on an isolated large AU
	// and when a burst subsides. Reuse storage within a sustained burst.
	// The next timestamp has not yet been passed to the decoder.
	large := v.packetBytes+int(v.packetSlack) > maxRetainedRTPBytes
	if large != v.largeRTP && pkt.Marker {
		if err := v.resetDepacketizer(); err != nil {
			return unit, err
		}
		v.largeRTP = large
	}
	random := v.randomAccess(au)
	au = v.parameterSets(au, random)
	if len(au) != 0 && (media.AccessUnit{Codec: v.codec, NALUs: au}).Size() > media.MaxAccessUnitSize {
		return unit, v.rejectOversized(pts)
	}
	if len(au) == 0 || starting && !random {
		return unit, nil
	}
	dts, err := v.dts.Extract(au, pts)
	if err != nil {
		return unit, fmt.Errorf("extract %s DTS: %w", v.codec, err)
	}
	if v.codec == media.CodecH264 && !starting && dts != pts {
		// While learning the reorder depth, mediacommon can estimate the
		// first reference DTS at the next B picture's PTS. Allow one ms
		// for timestamp rounding and one full PS step, regardless of the
		// clock offset applied on reconnect. Leave steady-state DTS alone.
		const millisecond = 90
		if !v.reordered && dts < pts && dts-v.lastDTS > millisecond {
			dts = max(dts-2*millisecond, v.lastDTS+millisecond)
		}
		v.reordered = true
		if dts > pts {
			if pts-v.lastDTS < millisecond {
				return unit, fmt.Errorf("H264 PTS %d leaves no PS clock step after DTS %d", pts, v.lastDTS)
			}
			dts = pts
		}
	}
	v.lastDTS = dts
	return media.AccessUnit{Codec: v.codec, NALUs: au, PTS90k: pts, DTS90k: dts, Random: random, Discontinuity: starting, Received: time.Now()}, nil
}

func (v *videoTrack) accountPacket(pts int64, size int) error {
	limit := media.MaxAccessUnitSize + packetizedAccessUnitAllowance
	if !v.packetSeen || v.packetPTS != pts {
		v.packetPTS, v.packetBytes, v.packetSlack, v.packetSeen = pts, 0, 0, true
	}
	if size < 0 || size > limit-v.packetBytes {
		return v.rejectOversized(pts)
	}
	v.packetBytes += size
	return nil
}

func (v *videoTrack) rejectOversized(pts int64) error {
	// The RTSP loop resets the track at the next timestamp. Drop retained
	// fragment references even if the camera now stops sending entirely.
	v.decoder = nil
	v.dropping, v.dropPTS = true, pts
	v.packetPTS, v.packetBytes, v.packetSlack, v.packetSeen = 0, 0, 0, false
	return errAccessUnitTooLarge
}

func (v *videoTrack) discardOversizedTimestamp(pts int64) bool {
	if !v.dropping {
		return false
	}
	if pts == v.dropPTS {
		return true
	}
	v.dropping = false
	return false
}

// Cache in-band changes as well as SDP parameters. A subscriber joining or
// recovering at any random access point needs the current parameter sets.
func (v *videoTrack) parameterSets(au [][]byte, random bool) [][]byte {
	firstParam, aud := 7, 9 // H.264 SPS, PPS
	if v.codec == media.CodecH265 {
		firstParam, aud = 32, 35 // H.265 VPS, SPS, PPS
	}
	payload := au[:0]
	hasPicture := false
	for _, nalu := range au {
		kind := int(nalu[0] & 0x1f)
		if v.codec == media.CodecH265 {
			kind = int(nalu[0] >> 1 & 0x3f)
			hasPicture = hasPicture || kind < 32
		} else {
			hasPicture = hasPicture || (kind >= 1 && kind <= 5)
		}
		if kind == aud {
			// gomedia inserts an AUD and needs to see the VCL NAL to emit a PSM.
			continue
		}
		index := kind - firstParam
		if index >= 0 && index < len(v.params) {
			// Queued pictures retain their parameter sets across changes.
			if !bytes.Equal(v.params[index], nalu) {
				v.params[index] = bytes.Clone(nalu)
				if v.codec == media.CodecH264 && index == 0 {
					v.reordered = false // the DTS extractor relearns on a new SPS
				}
			}
			if random {
				continue
			}
		}
		payload = append(payload, nalu)
	}
	// Standalone parameter sets update the cache but cannot advance the
	// picture watchdog or start a downstream decoder.
	if !hasPicture {
		return nil
	}
	if !random {
		return payload
	}
	for _, param := range v.params {
		if len(param) == 0 {
			return nil
		}
	}
	// gortsplib transfers the NALU slice to this AU. Reuse slots freed by
	// stripping in-band parameters and AUD. copy supports overlap.
	size := len(v.params) + len(payload)
	if size > cap(au) {
		au = make([][]byte, size)
	} else {
		au = au[:size]
	}
	copy(au[len(v.params):], payload)
	copy(au, v.params)
	return au
}
