package app

import (
	"bytes"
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

func TestSourceHistoryPSIsKeyframeAlignedAndBounded(t *testing.T) {
	ring := media.NewHistoryRing(media.HistoryLimits{MaxAge: time.Minute, MaxBytes: 1 << 20, MaxFrames: 8})
	base := time.Unix(600, 0)
	ring.Add(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 1}}, PTS90k: 9000, DTS90k: 9000, Received: base})
	ring.Add(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 2}}, Random: true, PTS90k: 18000, DTS90k: 18000, Received: base.Add(time.Second)})
	ring.Add(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{3, 4}, PTS90k: 27000, DTS90k: 27000, Received: base.Add(time.Second + 20*time.Millisecond)})
	gateway := &Gateway{inputs: map[string]*input{"cam": {source: &source.RTSPSource{ID: "cam", History: ring}}}}
	data, ok, err := gateway.SourceHistoryPS("cam", base.Add(500*time.Millisecond), 1<<20)
	if err != nil || !ok || len(data) == 0 {
		t.Fatalf("unexpected replay result: ok=%v bytes=%d err=%v", ok, len(data), err)
	}
	if len(data) < 4 || string(data[:4]) != string([]byte{0, 0, 1, 0xba}) {
		t.Fatalf("replay did not start with an MPEG-PS pack header: %x", data[:min(4, len(data))])
	}
	if exact, ok, err := gateway.SourceHistoryPS("cam", base.Add(500*time.Millisecond), len(data)); !ok || err != nil || !bytes.Equal(exact, data) {
		t.Fatalf("exact PS limit: got %d bytes, ok=%v, err=%v", len(exact), ok, err)
	}
	if partial, ok, err := gateway.SourceHistoryPS("cam", base.Add(500*time.Millisecond), len(data)-1); !ok || err != ErrHistoryReplayLimit || partial != nil {
		t.Fatalf("over PS limit: got %d bytes, ok=%v, err=%v", len(partial), ok, err)
	}
	if _, ok, err := gateway.SourceHistoryPS("cam", base.Add(500*time.Millisecond), 8); !ok || err != ErrHistoryReplayLimit {
		t.Fatalf("small replay budget was not rejected: ok=%v err=%v", ok, err)
	}
	if data, ok, err := gateway.SourceHistoryPS("missing", base, 1<<20); ok || data != nil || err != nil {
		t.Fatalf("missing source replay returned data: ok=%v data=%d err=%v", ok, len(data), err)
	}
}

func TestSourceHistoryPSRangeHonorsTimeShiftWindow(t *testing.T) {
	base := time.Unix(1100, 0)
	ring := media.NewHistoryRing(media.HistoryLimits{MaxAge: time.Minute, MaxBytes: 1 << 20, MaxFrames: 16})
	for _, unit := range []media.AccessUnit{
		{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 90000, DTS90k: 90000, Received: base},
		{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 2}}, PTS90k: 180000, DTS90k: 180000, Received: base.Add(time.Second)},
		{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 3}}, Random: true, PTS90k: 270000, DTS90k: 270000, Received: base.Add(2 * time.Second)},
		{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 4}}, Random: true, PTS90k: 360000, DTS90k: 360000, Received: base.Add(3 * time.Second)},
		{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 5}}, PTS90k: 450000, DTS90k: 450000, Received: base.Add(4 * time.Second)},
	} {
		ring.Add(unit)
	}
	gateway := &Gateway{inputs: map[string]*input{"cam": {source: &source.RTSPSource{ID: "cam", History: ring}}}}
	data, ok, err := gateway.SourceHistoryPSRange("cam", base.Add(500*time.Millisecond), base.Add(2500*time.Millisecond), 1<<20)
	if err != nil || !ok || len(data) == 0 {
		t.Fatalf("historical PS range failed: ok=%v bytes=%d err=%v", ok, len(data), err)
	}
	units, ok := gateway.SourceHistoryUnitsRange("cam", base.Add(500*time.Millisecond), base.Add(2500*time.Millisecond))
	if !ok || len(units) != 1 || !units[0].Random || units[0].PTS90k != 270000 {
		t.Fatalf("time-shift window was not keyframe aligned and bounded: ok=%v units=%+v", ok, units)
	}
}

func TestSourceHistoryPSRejectsCodecChangesWithinOneReplay(t *testing.T) {
	ring := media.NewHistoryRing(media.HistoryLimits{MaxAge: time.Minute, MaxBytes: 1 << 20, MaxFrames: 8})
	base := time.Unix(800, 0)
	ring.Add(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, Random: true, PTS90k: 9000, DTS90k: 9000, Received: base})
	ring.Add(media.AccessUnit{Codec: media.CodecH265, NALUs: [][]byte{{0x26, 1}}, Random: true, PTS90k: 18000, DTS90k: 18000, Received: base.Add(time.Second)})
	gateway := &Gateway{inputs: map[string]*input{"cam": {source: &source.RTSPSource{ID: "cam", History: ring}}}}
	if _, ok, err := gateway.SourceHistoryPS("cam", base, 1<<20); !ok || err == nil {
		t.Fatalf("history codec switch was silently accepted: ok=%v err=%v", ok, err)
	}
}
