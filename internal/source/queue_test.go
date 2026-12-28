package source

import (
	"encoding/json"
	"testing"

	"streambridge/internal/media"
)

func TestSourceSnapshotQueueBranches(t *testing.T) {
	f := media.NewLimitedFanout(media.Limits{QueueSize: 1, QueueBytes: 5})
	source := RTSPSource{ID: "simulated", Fanout: f}
	ps := f.Subscribe(t.Context())
	defer ps.Stop()
	au, ok := f.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe AU")
	}
	defer au.Stop()
	for range 2 {
		f.Publish(media.PSFrame{Codec: media.CodecH264, Marker: true, Payload: []byte{1, 2}})
	}
	f.PublishUnit(media.AccessUnit{Codec: media.CodecH265, NALUs: [][]byte{{0x02, 0x01}}})
	source.stats.oversizedAccessUnits.Add(1) // rejected during RTSP depacketization
	snapshot := source.Snapshot()
	if snapshot.Overflows != 2 || snapshot.OversizedAccessUnits != 1 || snapshot.PSQueue.OversizedUnits != 0 || snapshot.AUQueue.OversizedUnits != 0 {
		t.Fatalf("source and queue rejections conflated: %+v", snapshot)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		PS map[string]int `json:"ps_queue"`
		AU map[string]int `json:"au_queue"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.PS["queued_frames"] != 1 || decoded.PS["peak_bytes"] != 2 || decoded.PS["frame_overflows"] != 1 || decoded.AU["byte_overflows"] != 1 || decoded.AU["dropped_video"] != 1 {
		t.Fatalf("missing queue breakdown in status: %s", data)
	}
}
