package media

import (
	"testing"
	"time"
)

func TestHistoryRingBoundsAndPayloadOwnership(t *testing.T) {
	base := time.Unix(100, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: 10 * time.Second, MaxBytes: 64, MaxFrames: 4})
	video := []byte{1, 2, 3}
	nalu := []byte{0x65, 0xaa}
	if !ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{nalu}, Payload: video, Random: true, Received: base}) {
		t.Fatal("initial keyframe was rejected")
	}
	video[0], nalu[0] = 9, 9
	if !ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 0xbb}}, Received: base.Add(time.Second)}) {
		t.Fatal("predictive frame was rejected")
	}
	if !ring.Add(AccessUnit{Codec: CodecG711A, Payload: []byte{7}, Received: base.Add(2 * time.Second)}) {
		t.Fatal("audio frame was rejected")
	}
	if !ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x65, 0xcc}}, Random: true, Received: base.Add(3 * time.Second)}) {
		t.Fatal("second keyframe was rejected")
	}
	stats := ring.Stats()
	if stats.Frames != 4 || stats.Video != 3 || stats.Audio != 1 || stats.Keyframes != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	all := ring.SnapshotAll()
	if len(all) != 4 || all[0].Payload[0] != 1 || all[0].NALUs[0][0] != 0x65 {
		t.Fatalf("history did not clone payload ownership: %+v", all)
	}
	all[0].NALUs[0][0] = 99
	if ring.SnapshotAll()[0].NALUs[0][0] != 0x65 {
		t.Fatal("snapshot exposed internal NALU storage")
	}
	if got := ring.SnapshotSince(base.Add(500 * time.Millisecond)); len(got) != 1 || !got[0].Random || got[0].Received != base.Add(3*time.Second) {
		t.Fatalf("snapshot did not start at the next decodable keyframe: %+v", got)
	}
}

func TestHistoryRingDropsOversizedAndAgedEntries(t *testing.T) {
	base := time.Unix(200, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: time.Second, MaxBytes: 8, MaxFrames: 2})
	if ring.Add(AccessUnit{Codec: CodecH264, Payload: make([]byte, 9), Received: base}) {
		t.Fatal("oversized access unit was retained")
	}
	ring.Add(AccessUnit{Codec: CodecH264, Payload: []byte{1}, Received: base})
	ring.Add(AccessUnit{Codec: CodecH264, Payload: []byte{2}, Received: base.Add(500 * time.Millisecond)})
	ring.Add(AccessUnit{Codec: CodecH264, Payload: []byte{3}, Received: base.Add(2 * time.Second)})
	stats := ring.Stats()
	if stats.Frames != 1 || stats.Bytes != 1 || !stats.Oldest.Equal(base.Add(2*time.Second)) {
		t.Fatalf("age eviction failed: %+v", stats)
	}
}

func TestHistoryRingDoesNotReturnUndecodablePredictiveOnlyWindow(t *testing.T) {
	base := time.Unix(300, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: time.Minute, MaxBytes: 1024, MaxFrames: 8})
	ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 1}}, Received: base})
	if got := ring.SnapshotSince(base.Add(-time.Second)); got != nil {
		t.Fatalf("predictive-only history window was returned: %+v", got)
	}
}
