package media

import (
	"encoding/binary"
	"errors"
)

const psClockMask = 1<<33 - 1

var errInvalidProgramStream = errors.New("invalid MPEG-PS timestamp layout")

// SealInterruptedPS finds the structural tail needed to end the MPEG-PS
// packet that crosses sent. Bytes after header are elementary media and must
// be replaced with zeros. In a generated stream at most one PES is affected.
func SealInterruptedPS(payload []byte, sent int) (header []byte, zeros int) {
	if sent <= 0 || sent >= len(payload) || len(payload) < packHeaderSize || payload[3] != 0xba {
		return nil, 0
	}
	for len(payload) > 0 {
		size := psPacketSize(payload)
		if size == 0 || size == sent {
			return nil, 0
		}
		if size > sent {
			switch payload[3] {
			case 0xba, 0xbb, 0xbc: // pack/system header and program stream map
				return payload[sent:size], 0
			case audioStream, videoStream:
				if size < 9 {
					return nil, 0
				}
				end := 9 + int(payload[8])
				if end > size {
					return nil, 0
				}
				if sent >= end {
					return nil, size - sent
				}
				return payload[sent:end], size - end
			default:
				return nil, 0
			}
		}
		sent -= size
		payload = payload[size:]
	}
	return nil, 0
}

// PS pack headers carry a stuffing count. All remaining packets produced by
// ProgramMuxer carry an explicit 16-bit length, even if their elementary
// data happens to contain a start code.
func psPacketSize(data []byte) int {
	if len(data) < 6 || data[0] != 0 || data[1] != 0 || data[2] != 1 {
		return 0
	}
	var size int
	if data[3] == 0xba {
		if len(data) < packHeaderSize {
			return 0
		}
		size = packHeaderSize + int(data[13]&7)
	} else {
		size = 6 + int(binary.BigEndian.Uint16(data[4:6]))
	}
	if size > len(data) {
		return 0
	}
	return size
}

// WriteWithTimestampOffset shifts the RTP and MPEG-PS clocks by the same
// number of 90 kHz ticks. It expects a payload from ProgramMuxer. The writer
// consumes the borrowed payload synchronously. The caller still owns f.
func (f PSFrame) WriteWithTimestampOffset(offset90k int64, write func(uint32, []byte, bool) error) error {
	offset := uint64(offset90k) & psClockMask
	timestamp := f.Timestamp90k + uint32(offset)
	if offset == 0 || len(f.Payload) == 0 {
		return write(timestamp, f.Payload, f.Marker)
	}
	clocks, err := NewPSClockShift(f.Payload, offset90k)
	if err != nil {
		return err
	}
	data, owner := sharedPSBuffers.acquire(len(f.Payload))
	shifted := PSFrame{Payload: append(data, f.Payload...), buffer: owner}
	defer shifted.Release()
	if err := clocks.Apply(shifted.Payload); err != nil {
		return err
	}
	return write(timestamp, shifted.Payload, f.Marker)
}

// PSClockShift replaces SCR and PES times in sequential copies of a shared
// PS frame. Only the next clock field is held, even for a multi-megabyte IDR.
type PSClockShift struct {
	payload []byte
	offset  uint64
	scanned int
	written int
	start   int
	size    int
	clock   [10]byte // SCR (6), PTS (5), or PTS and DTS (10)
}

// NewPSClockShift validates the complete frame before a writer sends its
// first byte. Both passes skip elementary payloads using the packet lengths.
// The caller keeps payload immutable until the last Apply returns.
func NewPSClockShift(payload []byte, offset90k int64) (PSClockShift, error) {
	s := PSClockShift{payload: payload, offset: uint64(offset90k) & psClockMask}
	if len(payload) < packHeaderSize || payload[3] != 0xba || !s.next() {
		return PSClockShift{}, errInvalidProgramStream
	}
	for check := s; check.scanned < len(payload); {
		if !check.next() {
			return PSClockShift{}, errInvalidProgramStream
		}
	}
	return s, nil
}

// Apply consumes exactly the next len(dst) PS bytes, excluding transport
// headers. A clock can straddle two fragments or two separate TCP writes.
func (s *PSClockShift) Apply(dst []byte) error {
	pos := s.written
	if len(dst) > len(s.payload)-pos {
		return errInvalidProgramStream
	}
	s.written += len(dst)
	for s.start < s.written {
		skip := max(0, pos-s.start)
		n := copy(dst[max(0, s.start-pos):], s.clock[skip:s.size])
		if n+skip < s.size {
			break
		}
		if !s.next() {
			return errInvalidProgramStream
		}
	}
	return nil
}

func (s *PSClockShift) next() bool {
	for s.scanned < len(s.payload) {
		data := s.payload[s.scanned:]
		size := psPacketSize(data)
		if size == 0 {
			return false
		}
		start := s.scanned
		s.scanned += size
		switch data[3] {
		case 0xba:
			s.start = start + 4
			s.size = copy(s.clock[:], data[4:10])
			return shiftSCR(s.clock[:s.size], s.offset)
		case 0xbb, 0xbc: // system header and program stream map
		case audioStream, videoStream:
			s.start = start + 9
			if !s.readPES(data[6:size]) {
				return false
			}
			if s.size != 0 {
				return true
			}
		default:
			return false
		}
	}
	s.start = len(s.payload)
	return true
}

// ProgramDecodeTime recovers the 33rd clock bit only when a writer first
// observes a program or switches inputs. ProgramMuxer floors the SCR to
// milliseconds, so the exact DTS can be up to 89 ticks ahead of the SCR,
// including across a wrap. Raw RTP-only frames retain their 32-bit clock.
func (f *PSFrame) ProgramDecodeTime() (int64, bool) {
	if len(f.Payload) >= packHeaderSize && binary.BigEndian.Uint32(f.Payload) == 0x1ba {
		scr, ok := readSCR(f.Payload[4:10])
		if fraction := f.DecodeTime90k - uint32(scr); ok && fraction < 90 {
			return int64((scr + uint64(fraction)) & psClockMask), true
		}
	}
	return int64(f.DecodeTime90k), false
}

// MPEG-2 pack SCR base is split into 3, 15 and 15 bits.
func readSCR(data []byte) (uint64, bool) {
	if data[0]&0xc4 != 0x44 || data[2]&4 == 0 || data[4]&4 == 0 || data[5]&1 == 0 {
		return 0, false
	}
	high := uint64(data[0]>>3) & 7
	middle := uint64(data[0]&3)<<13 | uint64(data[1])<<5 | uint64(data[2]>>3)
	low := uint64(data[2]&3)<<13 | uint64(data[3])<<5 | uint64(data[4]>>3)
	return high<<30 | middle<<15 | low, true
}

// Keep the SCR extension and marker bits when replacing the base.
func shiftSCR(data []byte, offset uint64) bool {
	base, ok := readSCR(data)
	if !ok {
		return false
	}
	scr := (base + offset) & psClockMask
	data[0] = data[0]&0xc4 | byte(scr>>27)&0x38 | byte(scr>>28)&3
	data[1] = byte(scr >> 20)
	data[2] = data[2]&4 | byte(scr>>12)&0xf8 | byte(scr>>13)&3
	data[3] = byte(scr >> 5)
	data[4] = data[4]&7 | byte(scr<<3)
	return true
}

func (s *PSClockShift) readPES(data []byte) bool {
	if len(data) < 3 || data[0]&0xc0 != 0x80 || data[1]&0x3f != 0 || len(data)-3 < int(data[2]) {
		return false
	}
	s.size = copy(s.clock[:], data[3:3+int(data[2])])
	switch data[1] >> 6 {
	case 0:
		s.size = 0
		return true // no timestamp fields
	case 2:
		s.size = min(s.size, 5)
		return s.size == 5 && shiftPESTime(s.clock[:5], 2, s.offset)
	case 3:
		return s.size == 10 && shiftPESTime(s.clock[:5], 3, s.offset) && shiftPESTime(s.clock[5:], 1, s.offset)
	default:
		return false
	}
}

func shiftPESTime(data []byte, prefix byte, offset uint64) bool {
	if data[0]>>4 != prefix || data[0]&1 == 0 || data[2]&1 == 0 || data[4]&1 == 0 {
		return false
	}
	high := uint64(data[0]>>1) & 7
	middle := uint64(binary.BigEndian.Uint16(data[1:3]) >> 1)
	low := uint64(binary.BigEndian.Uint16(data[3:5]) >> 1)
	stamp := ((high<<30 | middle<<15 | low) + offset) & psClockMask
	data[0] = data[0]&0xf1 | byte(stamp>>29)&0x0e
	binary.BigEndian.PutUint16(data[1:3], uint16(stamp>>14)|1)
	binary.BigEndian.PutUint16(data[3:5], uint16(stamp<<1)|1)
	return true
}
