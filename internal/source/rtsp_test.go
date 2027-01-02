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
	var boundary videoBoundary
	var unit media.AccessUnit
	var err error
	consume := func(packet *rtp.Packet, pts int64) {
		unit, err = track.decode(packet, pts, len(unit.NALUs) == 0)
	}
	boundary.push(pkt, 90000, true, consume)
	if err != nil || len(unit.NALUs) != 0 {
		t.Fatalf("first packet should be buffered: %v", err)
	}
	for i := int64(1); i <= 3; i++ {
		pkt.Timestamp += 3000
		boundary.push(pkt, int64(pkt.Timestamp), true, consume)
		if err != nil || !unit.Random || unit.PTS90k != 90000+3000*(i-1) {
			t.Fatalf("buffered frame %d: PTS %d, error %v", i, unit.PTS90k, err)
		}
	}
}

func TestRTSPMissingMarkerAndInterruptedVideoFragment(t *testing.T) {
	camera, source, sub := startRecoveryCamera(t, 0)
	idr, predictive := camera.units[2][0], camera.units[1][0]
	sendUnmarked := func(seq uint16, frame uint32, payload []byte) {
		t.Helper()
		pkt := &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: 90000 + frame*3000},
			Payload: payload,
		}
		if err := camera.stream.WritePacketRTP(camera.media, pkt); err != nil {
			t.Fatal(err)
		}
	}
	// The marked P frame must be published together with the preceding
	// unmarked IDR, without waiting for a third packet.
	sendUnmarked(10, 0, idr)
	camera.video(t, 11, 1, predictive)
	first := assertFirstKeyframePS(t, sub)
	second := readPSFrame(t, sub)
	if first.Timestamp90k != 0 || second.Timestamp90k != 3000 || second.Random || !bytes.Contains(second.Payload, predictive) {
		t.Fatal("marked frame did not immediately follow the previous unmarked frame")
	}
	// Sequence numbers are continuous but the second half of a picture
	// belongs to another timestamp. Never concatenate these FU fragments.
	start := append([]byte{predictive[0]&0xe0 | 28, 0x80 | predictive[0]&31}, predictive[1:3]...)
	end := append([]byte{start[0], 0x40 | predictive[0]&31}, predictive[3:]...)
	sendUnmarked(12, 2, start)
	camera.video(t, 13, 3, end)
	camera.video(t, 14, 4, predictive)
	camera.video(t, 15, 5, idr)
	recovered := assertFirstKeyframePS(t, sub)
	if recovered.Timestamp90k <= second.Timestamp90k || !bytes.Contains(recovered.Payload, idr) || source.Snapshot().LostPackets != 0 {
		t.Fatal("broken fragment was joined or charged as a sequence gap")
	}
	camera.video(t, 16, 6, predictive)
	next := readPSFrame(t, sub)
	if next.Random || next.Timestamp90k != recovered.Timestamp90k+3000 || !bytes.Contains(next.Payload, predictive) {
		t.Fatal("video did not resume with the correct timestamp")
	}
	// A fresh NAL at the same timestamp cannot finish an open FU either.
	sendUnmarked(17, 7, start)
	camera.video(t, 18, 7, idr)
	if recovered := assertFirstKeyframePS(t, sub); !bytes.Contains(recovered.Payload, idr) || recovered.Timestamp90k <= next.Timestamp90k {
		t.Fatal("a new IDR did not supersede the incomplete NAL")
	}
}
