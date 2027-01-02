//go:build !lite && !liteweb

package virtualsource

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/bits"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

// CheckHEVC shares the encoder inventory with the filter preflight. A missing
// encoder must never silently turn a configured H.265 track into H.264.
func CheckHEVC() error {
	path, err := ffmpeginfo.Executable()
	if err != nil {
		return err
	}
	encoders, err := ffmpeginfo.VideoEncoders(path)
	if err != nil {
		return err
	}
	if !encoders.Has("libx265") {
		return errors.New("virtual_source.video_codec h265 requires FFmpeg with libx265")
	}
	return nil
}

func (s *Source) readEncoded(r io.Reader, audio media.Codec, publish func(media.AccessUnit) error) error {
	if s.spec.VideoCodec == "h265" {
		return readHEVC(r, audio, publish)
	}
	return ffmpeginfo.ReadFLV(r, audio, publish)
}

var errHEVCStream = errors.New("invalid HEVC output from FFmpeg")

// The local encoder emits a live Matroska segment with millisecond ticks,
// un-laced SimpleBlocks and in-band VPS/SPS/PPS. FFmpeg 4.x cannot carry HEVC
// in FLV. This private pipe keeps both tracks on one clock on every platform.
// Only the local encoder or remuxer writes it. Uploaded containers never
// enter this reader directly.
func readHEVC(r io.Reader, audio media.Codec, publish func(media.AccessUnit) error) error {
	stream := bufio.NewReaderSize(r, 32<<10)
	var segment, cluster bool
	var metadata uint64
	for {
		id, size, header, err := readElement(stream)
		if err != nil {
			if err == io.EOF && !cluster {
				return errHEVCStream
			}
			return err
		}
		switch id {
		case 0x18538067: // Segment has unknown length on a pipe.
			if segment || size != 1<<((header-4)*7)-1 {
				return errHEVCStream
			}
			segment = true
		case 0x1f43b675: // Cluster
			if !segment || size == 0 || size > media.MaxAccessUnitSize+1024 {
				return errHEVCStream
			}
			cluster = true
			if err := readCluster(stream, size, audio, publish); err != nil {
				return err
			}
		default: // Bounded EBML header, seek index, info, tracks and tags.
			metadata += header + size
			if cluster || metadata > 1<<20 {
				return errHEVCStream
			}
			if _, err := stream.Discard(int(size)); err != nil {
				return io.ErrUnexpectedEOF
			}
		}
	}
}

// EBML IDs keep their width marker. Lengths remove it. Keep lengths unsigned
// until they have been bounded, including on 32-bit systems.
func readElement(r *bufio.Reader) (id, size, header uint64, err error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, err
	}
	idWidth := 1 + bits.LeadingZeros8(first)
	if idWidth > 4 {
		return 0, 0, 0, errHEVCStream
	}
	id = uint64(first)
	for i := 1; i < idWidth; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, io.ErrUnexpectedEOF
		}
		id = id<<8 | uint64(b)
	}
	first, err = r.ReadByte()
	if err != nil {
		return 0, 0, 0, io.ErrUnexpectedEOF
	}
	sizeWidth := 1 + bits.LeadingZeros8(first)
	if sizeWidth > 8 {
		return 0, 0, 0, errHEVCStream
	}
	size = uint64(first & (0xff >> sizeWidth))
	for i := 1; i < sizeWidth; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, io.ErrUnexpectedEOF
		}
		size = size<<8 | uint64(b)
	}
	return id, size, uint64(idWidth + sizeWidth), nil
}

func readCluster(r *bufio.Reader, remaining uint64, audio media.Codec, publish func(media.AccessUnit) error) error {
	var base int64 = -1
	var pictureOrSound bool
	for remaining > 0 {
		id, size, header, err := readElement(r)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return io.ErrUnexpectedEOF
		}
		if err != nil || header+size > remaining {
			return errHEVCStream
		}
		remaining -= header + size
		switch id {
		case 0xe7: // Timestamp
			if base != -1 || size == 0 || size > 8 {
				return errHEVCStream
			}
			var stamp uint64
			for range size {
				b, err := r.ReadByte()
				if err != nil {
					return io.ErrUnexpectedEOF
				}
				stamp = stamp<<8 | uint64(b)
			}
			if stamp > math.MaxInt64/90-math.MaxInt16 {
				return errHEVCStream
			}
			base = int64(stamp)
		case 0xa3: // SimpleBlock
			if size <= 4 || base < 0 {
				return errHEVCStream
			}
			unit, err := readHEVCBlock(r, base, size-4, audio)
			if err != nil {
				return err
			}
			if err := publish(unit); err != nil {
				return err
			}
			pictureOrSound = true
		default:
			return errHEVCStream
		}
	}
	if !pictureOrSound {
		return errHEVCStream
	}
	return nil
}

func readHEVCBlock(r *bufio.Reader, base int64, size uint64, audio media.Codec) (media.AccessUnit, error) {
	header, err := r.Peek(4)
	if err != nil {
		return media.AccessUnit{}, io.ErrUnexpectedEOF
	}
	track, flags := header[0], header[3]
	pts := (base + int64(int16(binary.BigEndian.Uint16(header[1:3])))) * 90
	if pts < 0 || flags&0x7f != 0 {
		return media.AccessUnit{}, errHEVCStream
	}
	_, _ = r.Discard(4)
	switch track {
	case 0x81:
		if size > media.MaxAccessUnitSize {
			return media.AccessUnit{}, media.ErrAccessUnitTooLarge
		}
	case 0x82:
		if !isG711(audio) || size > 160 {
			return media.AccessUnit{}, errHEVCStream
		}
	default:
		return media.AccessUnit{}, errHEVCStream
	}
	// Each packet has its own immutable storage. A small audio packet can
	// never retain a large picture from the same cluster.
	data := make([]byte, int(size))
	if _, err := io.ReadFull(r, data); err != nil {
		return media.AccessUnit{}, io.ErrUnexpectedEOF
	}
	if track == 0x82 {
		return media.AccessUnit{Codec: audio, Payload: data, PTS90k: pts, DTS90k: pts}, nil
	}
	unit := media.AccessUnit{Codec: media.CodecH265, Random: flags&0x80 != 0, PTS90k: pts, DTS90k: pts}
	// x265 normally emits a single slice plus the three parameter sets at
	// each IDR. Reserve just those slice headers, never duplicate the frame.
	count := 1
	if unit.Random {
		count += 3
	}
	unit.NALUs = make([][]byte, 0, count)
	var picture, idr bool
	for len(data) > 0 {
		if len(data) < 7 || len(unit.NALUs) == h265.MaxNALUsPerAccessUnit {
			return media.AccessUnit{}, errHEVCStream
		}
		length := binary.BigEndian.Uint32(data[:4])
		data = data[4:]
		if length < 3 || length > uint32(len(data)) || data[0]&0x80 != 0 || data[1]&7 == 0 {
			return media.AccessUnit{}, errHEVCStream
		}
		typ := data[0] >> 1 & 63
		picture = picture || typ <= 31
		idr = idr || typ == 19 || typ == 20
		unit.NALUs = append(unit.NALUs, data[:length:length])
		data = data[length:]
	}
	if !picture || unit.Random != idr || idr && !unit.DecodableKeyframe() {
		return media.AccessUnit{}, errHEVCStream
	}
	return unit, nil
}
