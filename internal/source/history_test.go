package source

import (
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestSourceHistoryCapturesFramesWithoutActiveOutputSubscriber(t *testing.T) {
	base := time.Unix(700, 0)
	ring := media.NewHistoryRing(media.HistoryLimits{MaxAge: time.Minute, MaxBytes: 1024, MaxFrames: 8})
	src := &RTSPSource{ID: "cam", Fanout: media.NewFanout(4), History: ring}
	clock := &sourceClock{}
	unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 9000, DTS90k: 9000, Received: base}
	if err := src.publish(nil, clock, unit); err != nil {
		t.Fatal(err)
	}
	frames := ring.SnapshotAll()
	if len(frames) != 1 || !frames[0].Random || frames[0].PTS90k != 9000 {
		t.Fatalf("history did not retain inactive-source frame: %+v", frames)
	}
}
