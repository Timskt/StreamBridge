package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/source"
)

func TestSourceHistoryReturnsBoundedFrameMetadata(t *testing.T) {
	ring := media.NewHistoryRing(media.HistoryLimits{MaxAge: time.Minute, MaxBytes: 1024, MaxFrames: 8})
	base := time.Unix(500, 0)
	ring.Add(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 9000, DTS90k: 9000, Received: base})
	ring.Add(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{1, 2}, PTS90k: 18000, DTS90k: 18000, Received: base.Add(time.Second)})
	in := &input{source: &source.RTSPSource{ID: "cam", History: ring}}
	gateway := &Gateway{inputs: map[string]*input{"cam": in}}
	frames, ok := gateway.SourceHistory("cam", base.Add(-time.Second))
	if !ok || len(frames) != 2 || frames[0].Codec != string(media.CodecH264) || !frames[0].Random || frames[1].Bytes != 2 {
		t.Fatalf("unexpected source history: ok=%v frames=%+v", ok, frames)
	}
	if frames[0].ReceivedUnix != base.Unix() {
		t.Fatalf("received timestamp was not exported: %+v", frames[0])
	}
	encoded, err := json.Marshal(frames)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "payload") {
		t.Fatalf("source history exposed encoded payload: %s", encoded)
	}
}

func TestSourceHistoryRequiresAnEnabledHistoryRing(t *testing.T) {
	withoutHistory := &input{source: &source.RTSPSource{ID: "plain"}}
	gateway := &Gateway{inputs: map[string]*input{"plain": withoutHistory}}
	if frames, ok := gateway.SourceHistory("plain", time.Time{}); ok || frames != nil {
		t.Fatalf("source without history cache returned ok=%v frames=%v", ok, frames)
	}
	if frames, ok := gateway.SourceHistory("missing", time.Time{}); ok || frames != nil {
		t.Fatalf("unknown source returned ok=%v frames=%v", ok, frames)
	}
}
