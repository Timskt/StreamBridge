package source

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

func TestBackoffStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := newBackoff(time.Millisecond, time.Millisecond)
	if err := b.Wait(ctx, 0); err == nil {
		t.Fatal("expected context cancellation")
	}
}

func TestH265RandomAccessAndG711MuLawPS(t *testing.T) {
	// VPS, SPS, PPS and IDR header from mediacommon's H.265 DTS test stream.
	params := [][]byte{
		{0x40, 1, 0x0c, 1, 0xff, 0xff, 1, 0x60, 0, 0, 3, 0, 0x90, 0, 0, 3, 0, 0, 3, 0, 0x78, 0x99, 0x98, 9},
		{0x42, 1, 1, 1, 0x60, 0, 0, 3, 0, 0x90, 0, 0, 3, 0, 0, 3, 0, 0x78, 0xa0, 3, 0xc0, 0x80, 0x10, 0xe5,
			0x96, 0x66, 0x69, 0x24, 0xca, 0xe0, 0x10, 0, 0, 3, 0, 0x10, 0, 0, 3, 1, 0xe0, 0x80},
		{0x44, 1, 0xc1, 0x72, 0xb4, 0x62, 0x40},
	}
	idr := []byte{0x26, 1, 0xaf, 8, 0x42, 0x23, 0x48, 0x8a, 0x43, 0xe2}
	track := videoTrack{codec: media.CodecH265, format: &format.H265{}, randomAccess: h265.IsRandomAccess, params: make([][]byte, 3)}
	if err := track.reset(); err != nil {
		t.Fatal(err)
	}
	mux, err := media.NewProgramMuxer(media.CodecH265, media.CodecG711U)
	if err != nil {
		t.Fatal(err)
	}
	for _, param := range params {
		if _, err := track.decode(&rtp.Packet{Payload: param}, 0, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, ts := range []uint32{0, 90000} {
		pkt := &rtp.Packet{Header: rtp.Header{Marker: true, Timestamp: ts}, Payload: idr}
		unit, err := track.decode(pkt, int64(ts), ts == 0)
		if err != nil || !unit.Random || len(unit.NALUs) != 4 {
			t.Fatalf("missing HEVC random access frame at %d: %v", ts, err)
		}
		frames, err := mux.Mux(unit)
		if err != nil || len(frames) != 1 {
			t.Fatalf("mux H.265: %v", err)
		}
		for _, expected := range [][]byte{params[0], params[1], params[2], idr, {0, 0, 1, 0xbc}, {0x24, 0xe0}, {0x91, 0xc0}} {
			if !bytes.Contains(frames[0].Payload, expected) {
				t.Fatalf("missing HEVC parameters or PS stream map at %d: %x", ts, expected)
			}
		}
	}
	payload := bytes.Repeat([]byte{0xff}, 160)
	audio, err := mux.Mux(media.AccessUnit{Codec: media.CodecG711U, Payload: payload, PTS90k: 90000, DTS90k: 90000})
	if err != nil || len(audio) != 1 || audio[0].Marker || !bytes.HasSuffix(audio[0].Payload, payload) {
		t.Fatalf("invalid G.711 mu-law PS frame: %v", err)
	}
}

func TestVideoTimestampWithoutMarkerAndBadSPS(t *testing.T) {
	track := videoTrack{codec: media.CodecH264, format: &format.H264{PacketizationMode: 1}, randomAccess: h264.IsRandomAccess,
		params: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6, 0xe2}}}
	if err := track.reset(); err != nil {
		t.Fatal(err)
	}
	pkt := &rtp.Packet{Header: rtp.Header{Timestamp: 90000, Marker: true}, Payload: []byte{0x65, 0x88, 0x84, 0, 0x33, 0xff}}
	if _, err := track.decode(pkt, 0, true); err == nil {
		t.Fatal("accepted a truncated SPS when extracting the first DTS")
	}
	if err := track.reset(); err != nil {
		t.Fatal(err)
	}
	track.params[0] = fixtureSPS
	pkt.Marker = false
	if unit, err := track.decode(pkt, 90000, true); err != nil || len(unit.NALUs) != 0 {
		t.Fatalf("first packet should be buffered: %v", err)
	}
	for i := int64(1); i <= 3; i++ {
		pkt.Timestamp += 3000
		unit, err := track.decode(pkt, int64(pkt.Timestamp), i == 1)
		if err != nil || !unit.Random || unit.PTS90k != 90000+3000*(i-1) {
			t.Fatalf("buffered frame %d: PTS %d, error %v", i, unit.PTS90k, err)
		}
	}
}
