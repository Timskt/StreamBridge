package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"
)

func TestProgramDecodeTimeAcrossWraps(t *testing.T) {
	mux, err := NewProgramMuxer(CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, boundary := range []int64{1 << 32, 1 << 33} {
		for delta := int64(-90); delta <= 90; delta++ {
			dts := boundary + delta
			frames, err := mux.Mux(AccessUnit{Codec: CodecH264, PTS90k: dts + 3600, DTS90k: dts, NALUs: [][]byte{{0x41, 1}}})
			if err != nil || len(frames) != 1 {
				t.Fatalf("mux: %v", err)
			}
			f := frames[0]
			if got, ok := f.ProgramDecodeTime(); !ok || got != dts&psClockMask {
				t.Fatalf("DTS %d recovered as %d, valid %t", dts, got, ok)
			}
			f.DecodeTime90k += 90
			if got, ok := f.ProgramDecodeTime(); ok || got != int64(f.DecodeTime90k) {
				t.Fatalf("inconsistent SCR should use the raw clock, got %d, valid %t", got, ok)
			}
		}
	}
}

func TestWriteWithTimestampOffsetShiftsAllProgramStreamClocks(t *testing.T) {
	const beforeWrap = (1 << 33) - 9000
	mux, err := NewProgramMuxer(CodecH265, CodecG711A)
	if err != nil {
		t.Fatal(err)
	}
	// Include packet-like start codes inside an elementary stream and force
	// the muxer to spread one HEVC access unit over three PES packets.
	largeNAL := append([]byte{0x26, 1}, bytes.Repeat([]byte{0, 0, 1, 0xba}, 40000)...)
	units := []AccessUnit{
		{Codec: CodecH265, NALUs: [][]byte{largeNAL}, Random: true, PTS90k: beforeWrap + 3600, DTS90k: beforeWrap},
		{Codec: CodecH265, NALUs: [][]byte{{0x02, 1, 0x80}}, PTS90k: beforeWrap + 1800, DTS90k: beforeWrap + 1800},
		{Codec: CodecG711A, Payload: bytes.Repeat([]byte{0xaa}, 160), PTS90k: beforeWrap + 1890, DTS90k: beforeWrap + 1890},
	}
	for i, unit := range units {
		frame, err := mux.mux(unit, sharedPSBuffers)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(string(unit.Codec), func(t *testing.T) {
			defer frame.Release()
			original := bytes.Clone(frame.Payload)
			for _, offset := range []int64{1, 10000, -beforeWrap - 1, 1 << 32, -1 << 32} {
				err := frame.WriteWithTimestampOffset(offset, func(timestamp uint32, payload []byte, marker bool) error {
					if timestamp != uint32(unit.PTS90k+offset) || marker != frame.Marker || &payload[0] == &frame.Payload[0] {
						t.Fatalf("offset %d returned bad RTP timestamp/marker or shared storage", offset)
					}
					checkShiftedPack(t, original, payload, offset, []int{3, 1, 1}[i])
					return nil
				})
				if err != nil || !bytes.Equal(original, frame.Payload) {
					t.Fatalf("offset %d write returned %v or modified original PS", offset, err)
				}
			}
		})
	}
}

func TestPSClockShiftFragments(t *testing.T) {
	mux, err := NewProgramMuxer(CodecH265, "")
	if err != nil {
		t.Fatal(err)
	}
	const beforeWrap = 1<<33 - 900
	nalu := bytes.Repeat([]byte{0, 0, 1, 0xe0}, 192<<10)
	nalu[0], nalu[1] = 0x26, 1
	frame, err := mux.mux(AccessUnit{Codec: CodecH265, Random: true,
		PTS90k: beforeWrap + 3600, DTS90k: beforeWrap, NALUs: [][]byte{nalu}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(frame.Payload)
	for _, tc := range []struct {
		size   int
		offset int64
	}{{1, 9000}, {1399, -1 << 32}, {1400, 1<<32 + 90}, {32200, -beforeWrap - 1}} {
		clocks, err := NewPSClockShift(frame.Payload, tc.offset)
		if err != nil {
			t.Fatal(err)
		}
		out := bytes.Clone(frame.Payload)
		for i := 0; i < len(out); i += tc.size {
			if err := clocks.Apply(out[i:min(i+tc.size, len(out))]); err != nil {
				t.Fatalf("%d-byte fragments at byte %d: %v", tc.size, i, err)
			}
		}
		checkShiftedPack(t, original, out, tc.offset, 13)
		if !bytes.Equal(original, frame.Payload) {
			t.Fatal("a fragment write modified the original PS")
		}
		if err := clocks.Apply([]byte{0}); err != errInvalidProgramStream {
			t.Fatalf("accepted output beyond the end of the frame: %v", err)
		}
	}
}

func checkShiftedPack(t *testing.T, original, shifted []byte, offset int64, wantPES int) {
	t.Helper()
	var oldPack, newPack mpeg2.PSPackHeader
	if err := oldPack.Decode(codec.NewBitStream(original)); err != nil {
		t.Fatal(err)
	}
	if err := newPack.Decode(codec.NewBitStream(shifted)); err != nil {
		t.Fatal(err)
	}
	if newPack.System_clock_reference_base != uint64(int64(oldPack.System_clock_reference_base)+offset)&psClockMask {
		t.Fatalf("offset %d SCR got %d from %d", offset, newPack.System_clock_reference_base, oldPack.System_clock_reference_base)
	}
	newPack.System_clock_reference_base = oldPack.System_clock_reference_base
	if newPack != oldPack || len(original) != len(shifted) {
		t.Fatal("pack fields or length changed")
	}
	n := packHeaderSize + int(oldPack.Pack_stuffing_length)
	count := 0
	for n < len(original) {
		size := 6 + int(binary.BigEndian.Uint16(original[n+4:n+6]))
		oldPacket, newPacket := original[n:n+size], shifted[n:n+size]
		if oldPacket[3] == audioStream || oldPacket[3] == videoStream {
			count++
			var oldPES, newPES mpeg2.PesPacket
			if err := oldPES.Decode(codec.NewBitStream(oldPacket)); err != nil {
				t.Fatal(err)
			}
			if err := newPES.Decode(codec.NewBitStream(newPacket)); err != nil {
				t.Fatal(err)
			}
			if newPES.Pts != uint64(int64(oldPES.Pts)+offset)&psClockMask ||
				newPES.Dts != uint64(int64(oldPES.Dts)+offset)&psClockMask {
				t.Fatalf("offset %d PES %d: PTS %d -> %d, DTS %d -> %d", offset, count, oldPES.Pts, newPES.Pts, oldPES.Dts, newPES.Dts)
			}
			if !bytes.Equal(oldPacket[:9], newPacket[:9]) || !bytes.Equal(oldPacket[19:], newPacket[19:]) {
				t.Fatalf("packet %d payload or header fields changed", count)
			}
		} else if !bytes.Equal(oldPacket, newPacket) {
			t.Fatalf("PS control packet %02x changed", oldPacket[3])
		}
		n += size
	}
	if count != wantPES {
		t.Fatalf("read %d PES packets, want %d", count, wantPES)
	}
}

func TestWriteWithTimestampOffsetNoOpAndErrors(t *testing.T) {
	frame := PSFrame{Payload: []byte{1, 2, 3}, Timestamp90k: 90000, Marker: true}
	want := errors.New("writer error")
	write := func(timestamp uint32, payload []byte, marker bool) error {
		if timestamp != frame.Timestamp90k || !marker || &payload[0] != &frame.Payload[0] {
			t.Fatal("zero offset changed original frame")
		}
		return want
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if err := frame.WriteWithTimestampOffset(0, write); err != want {
			t.Fatalf("writer error = %v", err)
		}
	}); allocs != 0 {
		t.Fatalf("zero offset allocated %.1f times per frame", allocs)
	}
	if err := frame.WriteWithTimestampOffset(1<<33, write); err != want {
		t.Fatalf("full wrap was not a no-op: %v", err)
	}
	if err := frame.WriteWithTimestampOffset(1, func(uint32, []byte, bool) error {
		t.Fatal("attempted to write malformed program stream")
		return nil
	}); err != errInvalidProgramStream {
		t.Fatalf("malformed program stream returned %v", err)
	}
}

func TestWriteWithTimestampOffsetKeepsPackExtensionAndStuffing(t *testing.T) {
	pack := mpeg2.PSPackHeader{
		System_clock_reference_base: psClockMask, System_clock_reference_extension: 299,
		Program_mux_rate: 6106, Pack_stuffing_length: 3,
	}
	video := mpeg2.PesPacket{
		Stream_id: videoStream, PES_packet_length: 10, PTS_DTS_flags: 2, PES_header_data_length: 5,
		Pts: psClockMask, Pes_payload: []byte{0x13, 0x37},
	}
	buf := codec.NewBitStreamWriter(64)
	pack.Encode(buf)
	video.Encode(buf)
	frame := PSFrame{Payload: buf.Bits(), Timestamp90k: uint32(pack.System_clock_reference_base)}
	want := errors.New("writer error")
	err := frame.WriteWithTimestampOffset(2, func(timestamp uint32, payload []byte, _ bool) error {
		bits := codec.NewBitStream(payload)
		var shifted mpeg2.PSPackHeader
		if err := shifted.Decode(bits); err != nil {
			t.Fatal(err)
		}
		expected := pack
		expected.System_clock_reference_base = 1
		if shifted != expected || !bytes.Equal(payload[packHeaderSize:packHeaderSize+3], []byte{255, 255, 255}) {
			t.Fatalf("unexpected pack %+v", shifted)
		}
		var pes mpeg2.PesPacket
		if err := pes.Decode(bits); err != nil {
			t.Fatal(err)
		}
		if timestamp != 1 || pes.PTS_DTS_flags != 2 || pes.Pts != 1 || !bytes.Equal(pes.Pes_payload, video.Pes_payload) {
			t.Fatalf("RTP timestamp %d, unexpected PES %+v", timestamp, pes)
		}
		return want
	})
	if err != want {
		t.Fatalf("writer error = %v", err)
	}
	frame.Payload = frame.Payload[:len(frame.Payload)-1]
	if err := frame.WriteWithTimestampOffset(2, func(uint32, []byte, bool) error {
		t.Fatal("attempted to write a truncated PES")
		return nil
	}); err != errInvalidProgramStream {
		t.Fatalf("truncated PES returned %v", err)
	}
}

func TestSealInterruptedPS(t *testing.T) {
	mux, err := NewProgramMuxer(CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	// A following PES and PS-looking bytes in the video payload must not
	// influence the end boundary of the interrupted PES.
	nalu := append([]byte{0x65}, bytes.Repeat([]byte{0, 0, 1, 0xba}, 20000)...)
	frame, err := mux.mux(AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{nalu}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := frame.Payload
	system := packHeaderSize
	streamMap := system + 6 + int(binary.BigEndian.Uint16(payload[system+4:]))
	pes := streamMap + 6 + int(binary.BigEndian.Uint16(payload[streamMap+4:]))
	content := pes + pesHeaderSize
	boundary := content + maxPESPayload
	for _, tc := range []struct {
		name string
		sent int
		end  int
		zero int
	}{
		{"before-first-byte", 0, 0, 0},
		{"in-pack-start-code", 2, system, 0},
		{"pack-aligned", system, system, 0},
		{"inside-system-header", system + 4, streamMap, 0},
		{"inside-map", streamMap + 3, pes, 0},
		{"inside-PES-start-code", pes + 1, content, maxPESPayload},
		{"inside-PES-timestamps", content - 4, content, maxPESPayload},
		{"at-PES-content", content, content, maxPESPayload},
		{"inside-PES-content", content + 1200, content + 1200, maxPESPayload - 1200},
		{"last-PES-byte", boundary - 1, boundary - 1, 1},
		{"PES-aligned", boundary, boundary, 0},
		{"inside-following-PES", boundary + pesHeaderSize + 2, boundary + pesHeaderSize + 2, len(payload) - boundary - pesHeaderSize - 2},
		{"at-end", len(payload), len(payload), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header, zero := SealInterruptedPS(payload, tc.sent)
			if !bytes.Equal(header, payload[tc.sent:tc.end]) || zero != tc.zero {
				t.Fatalf("got %d header bytes and %d zeros, want %d/%d", len(header), zero, tc.end-tc.sent, tc.zero)
			}
		})
	}
	badHeader := bytes.Clone(payload[:pes+12])
	binary.BigEndian.PutUint16(badHeader[pes+4:], 6)
	for _, bad := range [][]byte{payload[:7], payload[:pes+12], badHeader, bytes.Repeat([]byte{1}, len(payload))} {
		if header, zero := SealInterruptedPS(bad, min(pes+7, len(bad)-1)); len(header) != 0 || zero != 0 {
			t.Fatal("malformed input provided bytes for recovery")
		}
	}
}
