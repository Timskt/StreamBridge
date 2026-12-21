package source

import (
	"bytes"
	"testing"

	"github.com/pion/rtcp"

	"streambridge/internal/media"
)

func TestRTSPUDPReorderDuplicateAndRecoverWithPLI(t *testing.T) {
	camera, source, sub := startKeyframeCamera(t, "udp", "auto", "96 nack pli")
	idr, predictive := camera.units[2][0], camera.units[1][0]
	send := func(index uint16, nalu []byte) {
		t.Helper()
		camera.video(t, 100+index, uint32(index), nalu)
	}
	expect := func(index uint32, key bool) {
		t.Helper()
		frame := readPSFrame(t, sub)
		wantTimestamp := index * 3000
		if frame.Timestamp90k != wantTimestamp || !frame.Marker || frame.Random != key || frame.Discontinuity != key {
			t.Fatalf("frame %d: timestamp=%d marker=%t random=%t discontinuity=%t", index, frame.Timestamp90k, frame.Marker, frame.Random, frame.Discontinuity)
		}
		// The PS muxer quantizes to milliseconds and adds a 40 ms lead.
		if pts, want := videoPTS(t, frame), (media.MillisecondsFrom90k(int64(wantTimestamp))+40)*90; pts != want {
			t.Fatalf("frame %d: PES PTS=%d, want %d", index, pts, want)
		}
		if key {
			for _, nalu := range [][]byte{camera.format.SPS, camera.format.PPS, idr} {
				if !bytes.Contains(frame.Payload, nalu) {
					t.Fatalf("frame %d: missing NALU %x", index, nalu)
				}
			}
		} else if !bytes.Contains(frame.Payload, predictive) {
			t.Fatalf("frame %d: missing predictive picture", index)
		}
	}

	send(0, idr)
	expect(0, true)
	send(2, predictive)
	send(2, predictive) // duplicate while awaiting packet 1
	send(1, predictive)
	send(1, predictive) // duplicate after delivery
	send(3, predictive)
	expect(1, false)
	expect(2, false)
	expect(3, false)
	if stats := source.Snapshot(); stats.LostPackets != 0 || stats.KeyframeRequests != 0 {
		t.Fatalf("reordering triggered loss recovery: lost=%d requests=%d", stats.LostPackets, stats.KeyframeRequests)
	}

	// Skip 96 packets, beyond gortsplib's 64-packet UDP reorder window.
	send(100, predictive)
	packet := camera.request(t)
	videoSSRC := camera.stream.Stats().Medias[camera.media].Formats[camera.format].LocalSSRC
	pli, ok := packet.(*rtcp.PictureLossIndication)
	if !ok || pli.SenderSSRC == 0 || pli.MediaSSRC != videoSSRC {
		t.Fatalf("got %v, want PLI for video SSRC %d", packet, videoSSRC)
	}
	if stats := source.Snapshot(); stats.LostPackets != 96 || stats.State != "waiting_keyframe" {
		t.Fatalf("after gap: lost=%d state=%s", stats.LostPackets, stats.State)
	}
	send(101, predictive)
	send(102, idr) // The camera sends only the picture. The source restores SPS and PPS.
	send(103, predictive)
	send(104, predictive)
	expect(102, true)
	expect(103, false)
	expect(104, false)
	if stats := source.Snapshot(); stats.State != "streaming" || stats.Retries != 0 || stats.KeyframeRequests != 1 {
		t.Fatalf("after recovery: state=%s retries=%d requests=%d", stats.State, stats.Retries, stats.KeyframeRequests)
	}
}
