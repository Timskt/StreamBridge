package source

import (
	"bytes"
	"errors"
	"testing"

	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type videoDecoderFunc func(*rtp.Packet) ([][]byte, error)

func (decode videoDecoderFunc) Decode(packet *rtp.Packet) ([][]byte, error) {
	return decode(packet)
}

type fixedDTSTracker struct{}

func (fixedDTSTracker) Initialize() {}

func (fixedDTSTracker) Extract(_ [][]byte, pts int64) (int64, error) {
	return pts, nil
}

func TestVideoTrackRejectsFragmentedAccessUnitAboveBound(t *testing.T) {
	track := &videoTrack{}
	first := media.MaxAccessUnitSize/2 + 33_000
	second := media.MaxAccessUnitSize/2 + 33_000
	if err := track.accountPacket(90_000, first); err != nil {
		t.Fatalf("first fragment rejected: %v", err)
	}
	if err := track.accountPacket(90_000, second); !errors.Is(err, errAccessUnitTooLarge) {
		t.Fatalf("oversized fragmented access unit returned %v", err)
	}
	if !track.discardOversizedTimestamp(90_000) {
		t.Fatal("packets from the oversized timestamp were not discarded")
	}
	if track.discardOversizedTimestamp(93_000) {
		t.Fatal("discard state continued after the next video timestamp")
	}
}

func TestVideoTrackRejectsDecodedAccessUnitAboveEightMiB(t *testing.T) {
	large := make([]byte, media.MaxAccessUnitSize-3)
	large[0] = 0x67
	previousSPS := []byte{0x67, 0x64, 0, 0x28}
	track := &videoTrack{
		codec:        media.CodecH264,
		randomAccess: func([][]byte) bool { return false },
		params:       [][]byte{previousSPS, {0x68, 1}},
		decoder: videoDecoderFunc(func(*rtp.Packet) ([][]byte, error) {
			return [][]byte{large}, nil
		}),
	}
	unit, err := track.decode(&rtp.Packet{Header: rtp.Header{Marker: true}, Payload: []byte{1}}, 90_000, false)
	if !errors.Is(err, errAccessUnitTooLarge) || len(unit.NALUs) != 0 {
		t.Fatalf("decoded access unit exceeded the hard limit: size=%d error=%v", unit.Size(), err)
	}
	if !bytes.Equal(track.params[0], previousSPS) {
		t.Fatal("oversized SPS was copied into the parameter cache before the AU limit check")
	}
}

func TestVideoTrackAcceptsAccessUnitExactlyAtEightMiB(t *testing.T) {
	exact := make([]byte, media.MaxAccessUnitSize-4)
	exact[0] = 0x41
	track := &videoTrack{
		codec:        media.CodecH264,
		randomAccess: func([][]byte) bool { return false },
		dts:          fixedDTSTracker{},
		decoder: videoDecoderFunc(func(*rtp.Packet) ([][]byte, error) {
			return [][]byte{exact}, nil
		}),
	}
	unit, err := track.decode(&rtp.Packet{Header: rtp.Header{Marker: true}, Payload: []byte{1}}, 90_000, false)
	if err != nil || unit.Size() != media.MaxAccessUnitSize {
		t.Fatalf("exactly budget-sized AU was rejected: size=%d error=%v", unit.Size(), err)
	}
}

func TestRepeatedParameterSetOwnership(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			params := [][]byte{{0x67, 1}, {0x68, 2}}
			picture := []byte{0x65, 3}
			if codec == media.CodecH265 {
				params = [][]byte{{0x40, 1}, {0x42, 1}, {0x44, 1}}
				picture = []byte{0x26, 1}
			}
			track := videoTrack{codec: codec, params: make([][]byte, len(params))}
			input := make([][]byte, len(params)+1)
			copy(input, params)
			input[len(params)] = picture
			first := track.parameterSets(input, true)
			repeated := make([][]byte, len(input))
			allocs := testing.AllocsPerRun(100, func() {
				copy(repeated, params)
				repeated[len(params)] = picture
				track.parameterSets(repeated, true)
			})
			if allocs != 0 {
				t.Fatalf("repeated sets allocated %.1f objects", allocs)
			}
			params[0][1] = 7
			changed := track.parameterSets([][]byte{params[0], picture}, true)
			params[0][1] = 9
			if first[0][1] != 1 || changed[0][1] != 7 || !bytes.Equal(changed[len(params)], picture) {
				t.Fatal("a queued parameter set was overwritten or the picture was lost")
			}
		})
	}
}
