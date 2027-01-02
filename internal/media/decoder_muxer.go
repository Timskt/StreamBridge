package media

import (
	"encoding/binary"
	"errors"
	"io"
)

// DecoderMuxer feeds a single FFmpeg pipe. Each Matroska SimpleBlock carries a
// complete Annex B picture with its own timestamp, even for large VBR frames.
// Unlike an elementary stream parser it needs no lookahead into the next AU.
type DecoderMuxer struct {
	codec   Codec
	header  []byte
	control bool
}

// Small EBML elements used only during startup, each under 127 bytes.
func ebmlElement(id uint32, data ...byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, id)
	for b[0] == 0 {
		b = b[1:]
	}
	b = append(b, 0x80|byte(len(data)))
	return append(b, data...)
}

func NewDecoderMuxer(codec Codec, width, height int) (*DecoderMuxer, error) {
	return newDecoderMuxer(codec, width, height, false)
}

// NewControlledDecoderMuxer adds a private per-picture control word for the
// image enhancement graph. The ordinary millisecond PTS is unchanged once
// the graph has consumed the sub-millisecond field. No external media output
// may receive this private transport.
func NewControlledDecoderMuxer(codec Codec, width, height int) (*DecoderMuxer, error) {
	return newDecoderMuxer(codec, width, height, true)
}

func newDecoderMuxer(codec Codec, width, height int, control bool) (*DecoderMuxer, error) {
	codecID := "V_MPEG4/ISO/AVC"
	if codec == CodecH265 {
		codecID = "V_MPEGH/ISO/HEVC"
	}
	if (codec != CodecH264 && codec != CodecH265) || width < 1 || height < 1 || width > 8192 || height > 8192 {
		return nil, errors.New("invalid decoder track")
	}
	ebml := ebmlElement(0x4282, []byte("matroska")...)
	ebml = append(ebml, ebmlElement(0x4287, 4)...)
	ebml = append(ebml, ebmlElement(0x4285, 2)...)
	header := ebmlElement(0x1a45dfa3, ebml...)
	header = append(header, 0x18, 0x53, 0x80, 0x67, 0xff) // unknown-length segment
	info := ebmlElement(0x2ad7b1, 0x0f, 0x42, 0x40)       // 1 ms ticks
	if control {
		info = ebmlElement(0x2ad7b1, 100) // 100 ns per tick, 10,000 control words per ms.
	}
	header = append(header, ebmlElement(0x1549a966, info...)...)
	track := ebmlElement(0xd7, 1)
	track = append(track, ebmlElement(0x73c5, 1)...)
	track = append(track, ebmlElement(0x83, 1)...)
	track = append(track, ebmlElement(0x86, []byte(codecID)...)...)
	video := ebmlElement(0xb0, byte(width>>8), byte(width))
	video = append(video, ebmlElement(0xba, byte(height>>8), byte(height))...)
	track = append(track, ebmlElement(0xe0, video...)...)
	header = append(header, ebmlElement(0x1654ae6b, ebmlElement(0xae, track...)...)...)
	return &DecoderMuxer{codec: codec, header: header, control: control}, nil
}

func (m *DecoderMuxer) WriteUnit(w io.Writer, u AccessUnit) error {
	return m.write(w, u, 0)
}

func (m *DecoderMuxer) WriteControlled(w io.Writer, u AccessUnit, control uint16) error {
	if !m.control || control >= 10000 {
		return errors.New("invalid private decoder control")
	}
	return m.write(w, u, control)
}

func (m *DecoderMuxer) write(w io.Writer, u AccessUnit, control uint16) error {
	size := u.annexBSize()
	if size > MaxAccessUnitSize {
		return ErrAccessUnitTooLarge
	}
	if u.Codec != m.codec || size == 0 || u.PTS90k < 0 {
		return errors.New("invalid decoder picture")
	}
	// Cluster ID, size, 64-bit timecode, SimpleBlock ID, size and track header.
	buf, owner := sharedPSBuffers.acquire(len(m.header) + 27 + size)
	defer (PSFrame{buffer: owner}).Release()
	buf = append(buf, m.header...)
	buf = append(buf, 0x1f, 0x43, 0xb6, 0x75)
	buf = binary.BigEndian.AppendUint32(buf, 0x10000000|uint32(size+19))
	buf = append(buf, 0xe7, 0x88)
	stamp := MillisecondsFrom90k(u.PTS90k)
	if m.control {
		stamp = stamp*10000 + uint64(control)
	}
	buf = binary.BigEndian.AppendUint64(buf, stamp)
	buf = append(buf, 0xa3)
	buf = binary.BigEndian.AppendUint32(buf, 0x10000000|uint32(size+4))
	var flags byte
	if u.Random {
		flags = 0x80
	}
	buf = append(buf, 0x81, 0, 0, flags)
	u.writeAnnexB(func(part []byte) { buf = append(buf, part...) })
	n, err := w.Write(buf)
	if err != nil {
		return err
	}
	if n != len(buf) {
		return io.ErrShortWrite
	}
	m.header = nil
	return nil
}
