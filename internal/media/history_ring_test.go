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

func TestHistoryRingLimitedSnapshotRejectsBeforeCloningOversizedWindow(t *testing.T) {
	base := time.Unix(400, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: time.Minute, MaxBytes: 1024, MaxFrames: 8})
	ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, Received: base})
	ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x41, 2, 3}}, Received: base.Add(time.Second)})
	if units, fits := ring.SnapshotSinceLimited(base, 4); fits || units != nil {
		t.Fatalf("oversized snapshot was copied or accepted: fits=%v units=%+v", fits, units)
	}
	if units, fits := ring.SnapshotSinceLimited(base, 8); !fits || len(units) != 2 {
		t.Fatalf("bounded snapshot was rejected: fits=%v units=%+v", fits, units)
	}
}

func TestHistoryRingRangeStartsAtDecodableFrameAndStopsAtRequestedTime(t *testing.T) {
	base := time.Unix(500, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: time.Minute, MaxBytes: 1024, MaxFrames: 16})
	for _, unit := range []AccessUnit{
		{Codec: CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 90000, Received: base},
		{Codec: CodecH264, NALUs: [][]byte{{0x41, 2}}, PTS90k: 180000, Received: base.Add(time.Second)},
		{Codec: CodecH264, NALUs: [][]byte{{0x65, 3}}, Random: true, PTS90k: 270000, Received: base.Add(2 * time.Second)},
		{Codec: CodecG711A, Payload: []byte{0x55}, PTS90k: 315000, Received: base.Add(2500 * time.Millisecond)},
		{Codec: CodecH264, NALUs: [][]byte{{0x65, 4}}, Random: true, PTS90k: 360000, Received: base.Add(3 * time.Second)},
		{Codec: CodecH264, NALUs: [][]byte{{0x41, 5}}, PTS90k: 450000, Received: base.Add(4 * time.Second)},
	} {
		ring.Add(unit)
	}

	units := ring.SnapshotRange(base.Add(500*time.Millisecond), base.Add(2500*time.Millisecond))
	if len(units) != 2 || !units[0].Random || units[0].PTS90k != 270000 || units[1].Codec != CodecG711A {
		t.Fatalf("range did not start at its next random-access unit or stop at the requested time: %+v", units)
	}
	if limited, fits := ring.SnapshotRangeLimited(base.Add(500*time.Millisecond), base.Add(2500*time.Millisecond), 2); fits || limited != nil {
		t.Fatalf("oversized time-shift range was cloned: fits=%v units=%+v", fits, limited)
	}
	if empty := ring.SnapshotRange(base.Add(5*time.Second), base.Add(6*time.Second)); len(empty) != 0 {
		t.Fatalf("future range returned history units: %+v", empty)
	}
}

func TestHistoryRingMetadataRangeContainsNoMediaPayload(t *testing.T) {
	base := time.Unix(600, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: time.Minute, MaxBytes: 16 << 20, MaxFrames: 8})
	ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 9000, Received: base})
	ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{make([]byte, 8<<20)}, PTS90k: 18000, Received: base.Add(time.Second)})

	metadata := ring.MetadataRange(base, base.Add(time.Second))
	if len(metadata) != 2 || metadata[0].Bytes != 2 || metadata[1].Bytes != 8<<20 || !metadata[0].Random {
		t.Fatalf("unexpected metadata-only range: %+v", metadata)
	}
}
