package source

import (
	"bytes"
	"errors"
	"fmt"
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
	packetSeen   bool
	dropPTS      int64
	dropping     bool
	decoder      interface {
		Decode(*rtp.Packet) ([][]byte, error)
	}
	dts interface {
		Initialize()
		Extract([][]byte, int64) (int64, error)
	}
	buffered    bool
	bufferedPTS int64
}

const packetizedAccessUnitAllowance = 64 << 10

var errAccessUnitTooLarge = errors.New("RTSP video access unit exceeds 8 MiB")

func (v *videoTrack) reset() error {
	// Initialize alone does not discard queued fragments or prior DTS state.
	v.buffered = false
	v.packetPTS, v.packetBytes, v.packetSeen = 0, 0, false
	var err error
	switch f := v.format.(type) {
	case *format.H264:
		v.decoder, err = f.CreateDecoder()
		v.dts = &h264.DTSExtractor{}
	case *format.H265:
		v.decoder, err = f.CreateDecoder()
		v.dts = &h265.DTSExtractor{}
	default:
		return fmt.Errorf("unsupported video format %T", f)
	}
	v.dts.Initialize()
	return err
}

func (v *videoTrack) decode(pkt *rtp.Packet, pts int64, starting bool) (media.AccessUnit, error) {
	var unit media.AccessUnit
	if err := v.accountPacket(pts, len(pkt.Payload)); err != nil {
		return unit, err
	}
	au, err := v.decoder.Decode(pkt)
	switch err {
	case rtph264.ErrNonStartingPacketAndNoPrevious, rtph265.ErrNonStartingPacketAndNoPrevious:
		return unit, nil
	case rtph264.ErrMorePacketsNeeded, rtph265.ErrMorePacketsNeeded:
		if !v.buffered && !pkt.Marker {
			v.bufferedPTS, v.buffered = pts, true
		}
		return unit, nil
	case nil:
	default:
		return unit, err
	}
	// gortsplib also emits a buffered AU when the next timestamp arrives
	// without a marker. The new packet then belongs to the next AU.
	if v.buffered && v.bufferedPTS != pts {
		pts, v.bufferedPTS = v.bufferedPTS, pts
	} else {
		v.buffered = false
	}
	if len(au) != 0 && (media.AccessUnit{Codec: v.codec, NALUs: au}).Size() > media.MaxAccessUnitSize {
		v.dropping, v.dropPTS = true, pts
		return unit, errAccessUnitTooLarge
	}
	random := v.randomAccess(au)
	au = v.parameterSets(au, random)
	if len(au) != 0 && (media.AccessUnit{Codec: v.codec, NALUs: au}).Size() > media.MaxAccessUnitSize {
		v.dropping, v.dropPTS = true, pts
		return unit, errAccessUnitTooLarge
	}
	if len(au) == 0 || starting && !random {
		return unit, nil
	}
	dts, err := v.dts.Extract(au, pts)
	if err != nil {
		return unit, fmt.Errorf("extract %s DTS: %w", v.codec, err)
	}
	return media.AccessUnit{Codec: v.codec, NALUs: au, PTS90k: pts, DTS90k: dts, Random: random, Discontinuity: starting, Received: time.Now()}, nil
}

func (v *videoTrack) accountPacket(pts int64, size int) error {
	limit := media.MaxAccessUnitSize + packetizedAccessUnitAllowance
	if !v.packetSeen || v.packetPTS != pts {
		v.packetPTS, v.packetBytes, v.packetSeen = pts, 0, true
	}
	if size < 0 || size > limit-v.packetBytes {
		v.dropping, v.dropPTS = true, pts
		v.packetPTS, v.packetBytes, v.packetSeen = 0, 0, false
		return errAccessUnitTooLarge
	}
	v.packetBytes += size
	return nil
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
