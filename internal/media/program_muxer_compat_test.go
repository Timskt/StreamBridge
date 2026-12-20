package media

import (
	"bytes"
	"testing"

	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"
)

func TestProgramMuxRateAndBound(t *testing.T) {
	for _, tc := range []struct {
		kbps        int
		rate, bound uint32
	}{
		{0, 6106, 26234}, {201, 503, 26234}, {64000, 160000, 160000}, {1677721, 4194303, 4194303},
	} {
		mux, err := NewProgramMuxerWithRate(CodecH265, CodecG711U, tc.kbps)
		if err != nil {
			t.Fatal(err)
		}
		frames, err := mux.Mux(AccessUnit{Codec: CodecH265, Random: true, NALUs: [][]byte{{0x26, 1}}})
		if err != nil || len(frames) != 1 {
			t.Fatalf("PS frame: %v", err)
		}
		bits := codec.NewBitStream(frames[0].Payload)
		var pack mpeg2.PSPackHeader
		var system mpeg2.System_header
		if err := pack.Decode(bits); err != nil {
			t.Fatal(err)
		}
		if err := system.Decode(bits); err != nil {
			t.Fatal(err)
		}
		if pack.Program_mux_rate != tc.rate || system.Rate_bound != tc.bound {
			t.Fatalf("%d kbit/s produced rate %d, bound %d", tc.kbps, pack.Program_mux_rate, system.Rate_bound)
		}
	}
	if _, err := NewProgramMuxerWithRate(CodecH264, "", 1677722); err == nil {
		t.Fatal("accepted rate exceeding 22 bits")
	}
}

func TestProgramMuxerMatchesGomedia(t *testing.T) {
	// First H.264 NALU leaves two bytes in the first PES, splitting the
	// following Annex B start code. Other sizes straddle the 16-bit limit.
	const maxPayload = 65535 - 13
	h264 := []AccessUnit{
		{Codec: CodecH264, NALUs: [][]byte{{0x41, 0x80}}},
		{Codec: CodecH264, NALUs: [][]byte{{0x09, 0xf0}, {0x65, 0x88}}, Random: true},
		{Codec: CodecH264, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}, Random: true, Discontinuity: true},
		{Codec: CodecH264, NALUs: [][]byte{bytes.Repeat([]byte{0x41}, maxPayload-12), {0x41, 0x9a}}},
		{Codec: CodecH264, NALUs: [][]byte{bytes.Repeat([]byte{0x65}, maxPayload-10)}},
		{Codec: CodecH264, NALUs: [][]byte{bytes.Repeat([]byte{0x65}, maxPayload-9)}},
		{Codec: CodecH264, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}}},
	}
	h265 := []AccessUnit{
		{Codec: CodecH265, NALUs: [][]byte{{0x40, 1}, {0x42, 1}, {0x44, 1}, {0x26, 1}}, Random: true},
		{Codec: CodecH265, NALUs: [][]byte{{0x02, 1}}},
		{Codec: CodecH265, NALUs: [][]byte{{0x46, 1, 0x50}, {0x26, 1}}, Random: true},
		{Codec: CodecH265, NALUs: [][]byte{{0x42, 1}, bytes.Repeat([]byte{0x2a, 1}, 120<<10)}, Random: true}, // CRA
		{Codec: CodecH265, NALUs: [][]byte{{0x28, 1}, {0x02, 1}}},
	}
	for _, tc := range []struct {
		video, audio         Codec
		videoType, audioType mpeg2.PS_STREAM_TYPE
		units                []AccessUnit
	}{
		{CodecH264, "", mpeg2.PS_STREAM_H264, 0, h264},
		{CodecH265, "", mpeg2.PS_STREAM_H265, 0, h265},
		{CodecH264, CodecG711A, mpeg2.PS_STREAM_H264, mpeg2.PS_STREAM_G711A,
			append(h264, AccessUnit{Codec: CodecG711A, Payload: bytes.Repeat([]byte{0xd5}, 160)})},
		{CodecH265, CodecG711U, mpeg2.PS_STREAM_H265, mpeg2.PS_STREAM_G711U,
			append([]AccessUnit{{Codec: CodecG711U, Payload: bytes.Repeat([]byte{0xff}, maxPayload+1)}}, h265...)},
	} {
		t.Run(string(tc.video)+"+"+string(tc.audio), func(t *testing.T) {
			muxer, err := NewProgramMuxer(tc.video, tc.audio)
			if err != nil {
				t.Fatal(err)
			}
			ref := mpeg2.NewPsMuxer()
			videoID := ref.AddStream(tc.videoType)
			var audioID uint8
			if tc.audio != "" {
				audioID = ref.AddStream(tc.audioType)
			}
			var want []byte
			ref.OnPacket = func(p []byte) { want = append(want, p...) }
			for i, unit := range tc.units {
				unit.DTS90k = int64(i) * 3003
				if i == len(tc.units)-1 {
					unit.DTS90k += 1 << 33
				}
				unit.PTS90k = unit.DTS90k + 3003
				stream, data := audioID, unit.Payload
				if unit.IsVideo() {
					stream, data = videoID, unit.AnnexB()
				}
				want = want[:0]
				if err := ref.Write(stream, data, MillisecondsFrom90k(unit.PTS90k)+40, MillisecondsFrom90k(unit.DTS90k)+40); err != nil {
					t.Fatal(err)
				}
				frames, err := muxer.Mux(unit)
				if err != nil || len(frames) != 1 {
					t.Fatalf("unit %d: muxed %d frames: %v", i, len(frames), err)
				}
				frame := frames[0]
				if !bytes.Equal(frame.Payload, want) {
					t.Fatalf("unit %d: PS differs from gomedia (got %d bytes, want %d)", i, len(frame.Payload), len(want))
				}
				if frame.Timestamp90k != uint32(unit.PTS90k) || frame.Random != unit.Random || frame.Marker != unit.IsVideo() ||
					frame.Discontinuity != unit.Discontinuity || frame.RecoveryRequired != unit.Discontinuity {
					t.Fatalf("unit %d: frame metadata changed", i)
				}
			}
		})
	}
}

func TestProgramMuxerPublishedFramesOwnPayload(t *testing.T) {
	muxer, err := NewProgramMuxer(CodecH264, CodecG711A)
	if err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte{0x65, 0x88}, 1<<20)
	audio := bytes.Repeat([]byte{0xd5}, 160)
	var published []PSFrame
	var originals [][]byte
	for _, unit := range []AccessUnit{
		{Codec: CodecH264, NALUs: [][]byte{large}},
		{Codec: CodecG711A, Payload: audio},
		{Codec: CodecH264, NALUs: [][]byte{{0x41, 0x88}}},
		{Codec: CodecG711A, Payload: bytes.Repeat([]byte{0x55}, 160)},
	} {
		frames, err := muxer.Mux(unit)
		if err != nil || len(frames) != 1 {
			t.Fatalf("muxed %d frames: %v", len(frames), err)
		}
		payload := frames[0].Payload
		if cap(payload) != len(payload) {
			t.Fatalf("payload has excess capacity: len=%d cap=%d", len(payload), cap(payload))
		}
		published = append(published, frames[0])
		originals = append(originals, bytes.Clone(payload))
	}
	clear(large)
	clear(audio)
	for i, frame := range published {
		if !bytes.Equal(frame.Payload, originals[i]) {
			t.Fatalf("frame %d changed after input reuse or subsequent mux", i)
		}
	}
}
