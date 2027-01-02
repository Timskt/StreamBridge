package media

import (
	"testing"
	"time"
)

func TestHistorySnapshotVideoAtBoundsAndOwnership(t *testing.T) {
	base := time.Unix(100, 0)
	ring := NewHistoryRing(HistoryLimits{MaxAge: time.Minute, MaxBytes: 1024, MaxFrames: 20})
	for i := range 7 {
		unit := AccessUnit{Codec: CodecH264, NALUs: [][]byte{{5, byte(i)}}, DTS90k: int64(i), PTS90k: int64(i),
			Received: base.Add(time.Duration(i) * time.Second), Random: i == 1 || i == 5}
		if i == 3 {
			unit.Codec, unit.NALUs, unit.Payload = CodecG711U, nil, []byte{1, 2, 3}
		}
		ring.Add(unit)
	}
	now := base.Add(6 * time.Second)
	want := base.Add(4*time.Second + 500*time.Millisecond)
	units, fits := ring.SnapshotVideoAt(want, now, 3*time.Second, 18, 3)
	if !fits || len(units) != 3 || units[0].DTS90k != 1 || units[2].DTS90k != 4 {
		t.Fatalf("selected unexpected group: %v, %+v", fits, units)
	}
	units[0].NALUs[0][1] = 99
	units, _ = ring.SnapshotVideoAt(want, now, 3*time.Second, 18, 3)
	if units[0].NALUs[0][1] != 1 {
		t.Fatal("snapshot did not copy its payload")
	}
	for _, tc := range []struct {
		age           time.Duration
		bytes, frames int
	}{{3 * time.Second, 17, 3}, {3 * time.Second, 18, 2}, {time.Second, 18, 3}} {
		if got, fits := ring.SnapshotVideoAt(want, now, tc.age, tc.bytes, tc.frames); fits || got != nil {
			t.Fatalf("budget was not enforced: %+v", tc)
		}
	}
	for _, tc := range []struct {
		at, now time.Time
	}{{base, now}, {want, base.Add(2 * time.Minute)}} {
		if got, fits := ring.SnapshotVideoAt(tc.at, tc.now, time.Minute, 1024, 20); !fits || got != nil {
			t.Fatal("returned video without a fresh decodable GOP")
		}
	}
}

func TestHistorySnapshotDoesNotCrossCodecOrDiscontinuity(t *testing.T) {
	base := time.Unix(50, 0)
	for _, boundary := range []AccessUnit{
		{Codec: CodecH265}, {Codec: CodecH264, Discontinuity: true}, {Codec: CodecH264, Placeholder: true},
	} {
		ring := NewHistoryRing(HistoryLimits{})
		ring.Add(AccessUnit{Codec: CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, Received: base})
		boundary.NALUs, boundary.DTS90k, boundary.PTS90k = [][]byte{{1, 1}}, 90, 90
		boundary.Received = base.Add(time.Second)
		ring.Add(boundary)
		if got, fits := ring.SnapshotVideoAt(boundary.Received, boundary.Received, time.Minute, 1024, 20); !fits || got != nil {
			t.Fatalf("returned illegal group across boundary %+v", boundary)
		}
		recovered := base.Add(2 * time.Second)
		ring.Add(AccessUnit{Codec: boundary.Codec, NALUs: [][]byte{{0x65, 2}}, Random: true, Discontinuity: true,
			DTS90k: 180, PTS90k: 180, Received: recovered})
		if got, fits := ring.SnapshotVideoAt(recovered, recovered, time.Minute, 1024, 20); !fits || len(got) != 1 || !got[0].Discontinuity {
			t.Fatal("new random-access point did not recover screenshot")
		}
	}
}
