//go:build !lite && !liteweb

package ffmpeginfo

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/media"
)

// ErrFLV reports malformed or unexpected output from the encoder.
var ErrFLV = errors.New("invalid AVC output from FFmpeg")

// ReadFLV reads timestamped H.264 and optional mono G.711 access units.
// FLV tags carry both a timestamp and a complete picture length. An Annex B
// pipe would lose timestamps and delay each picture until the next delimiter.
func ReadFLV(r io.Reader, audio media.Codec, publish func(media.AccessUnit) error) error {
	stream := bufio.NewReaderSize(r, 32<<10)
	var header [13]byte
	if _, err := io.ReadFull(stream, header[:]); err != nil {
		return err
	}
	if !bytes.Equal(header[:4], []byte("FLV\x01")) || binary.BigEndian.Uint32(header[5:9]) != 9 {
		return ErrFLV
	}
	var params [][]byte
	var videoClock, audioClock flvClock
	for {
		if _, err := io.ReadFull(stream, header[:11]); err != nil {
			return err
		}
		length := uint24(header[1:4])
		switch header[0] {
		case 8:
			if audio == "" || length < 2 || length > 160+1 {
				return ErrFLV
			}
		case 9:
			if length < 5 || length > h264.MaxAccessUnitSize+4*h264.MaxNALUsPerAccessUnit+5 {
				return ErrFLV
			}
		default:
			return ErrFLV
		}
		body := make([]byte, length+4)
		if _, err := io.ReadFull(stream, body); err != nil {
			return err
		}
		if binary.BigEndian.Uint32(body[length:]) != uint32(length+11) {
			return ErrFLV
		}
		stamp := int64(uint24(header[4:7])) | int64(header[7]&127)<<24
		if header[0] == 8 {
			format := body[0] >> 4
			if body[0]&1 != 0 || !(audio == media.CodecG711A && format == 7 || audio == media.CodecG711U && format == 8) {
				return ErrFLV
			}
			pts := audioClock.unwrap(stamp) * 90
			if err := publish(media.AccessUnit{Codec: audio, Payload: body[1:length:length], PTS90k: pts, DTS90k: pts}); err != nil {
				return err
			}
			continue
		}
		if body[0]&15 != 7 {
			return ErrFLV
		}
		switch body[1] {
		case 0: // AVCDecoderConfigurationRecord
			// With in-band headers FFmpeg can emit an empty sequence header
			// followed by extract_extradata's real SPS/PPS before the IDR.
			// The picture path still requires a complete configuration.
			if length == 5 && len(params) == 0 {
				continue
			}
			var err error
			params, err = parameterSets(body[5:length])
			if err != nil {
				return err
			}
		case 1:
			// B frames are disabled, so composition offsets must be zero.
			if uint24(body[2:5]) != 0 || len(params) == 0 {
				return ErrFLV
			}
			var nalus h264.AVCC
			if err := nalus.Unmarshal(body[5:length]); err != nil {
				return ErrFLV
			}
			picture, random := false, false
			payload := nalus[:0]
			for _, nalu := range nalus {
				switch nalu[0] & 31 {
				case 7, 8, 9: // prepend current SPS/PPS below, muxer supplies AUD
					continue
				case 5:
					random = true
					picture = true
				case 1:
					picture = true
				}
				payload = append(payload, nalu)
			}
			if !picture {
				return ErrFLV
			}
			if random {
				payload = append(params[:len(params):len(params)], payload...)
			}
			pts := videoClock.unwrap(stamp) * 90
			if err := publish(media.AccessUnit{Codec: media.CodecH264, NALUs: payload, Random: random, PTS90k: pts, DTS90k: pts}); err != nil {
				return err
			}
		default:
			return ErrFLV
		}
	}
}

// FFmpeg FLV muxing wraps its signed 31-bit millisecond clock after about
// 25 days. Each interleaved track extends its own clock.
type flvClock int64

func (clock *flvClock) unwrap(stamp int64) int64 {
	const wrap = 1 << 31
	elapsed := int64(*clock)
	stamp += elapsed &^ (wrap - 1)
	if stamp+wrap/2 < elapsed {
		stamp += wrap
	}
	*clock = flvClock(stamp)
	return stamp
}

func uint24(b []byte) int {
	return int(b[0])<<16 | int(b[1])<<8 | int(b[2])
}

func parameterSets(b []byte) ([][]byte, error) {
	if len(b) < 7 || b[0] != 1 || b[4]&3 != 3 {
		return nil, ErrFLV
	}
	b = b[5:]
	var params [][]byte
	for _, typ := range []byte{7, 8} {
		if len(b) == 0 {
			return nil, ErrFLV
		}
		count := int(b[0])
		if typ == 7 {
			count &= 31
		}
		if count == 0 || count > 16 {
			return nil, ErrFLV
		}
		b = b[1:]
		for range count {
			if len(b) < 3 {
				return nil, ErrFLV
			}
			length := int(binary.BigEndian.Uint16(b))
			b = b[2:]
			if length == 0 || length > len(b) || b[0]&31 != typ {
				return nil, ErrFLV
			}
			params = append(params, b[:length])
			b = b[length:]
		}
	}
	return params, nil
}
