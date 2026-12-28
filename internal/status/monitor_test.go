package status

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestFirstFrameAndOutputStallAreSeparate(t *testing.T) {
	start := time.Now()
	monitor := NewMonitor(start, 5, nil)
	sample := func(n uint64, wait, gap int64) Snapshot {
		f := Flow{Generation: 1, VideoFrames: n, Bytes: 1000 * n}
		target := Target{ID: "dest", DeviceID: "d1", State: "registered", Sessions: 1, FirstFrameWait: wait, VideoGap: gap, Flow: f}
		return Snapshot{Running: true, Sources: []Source{{ID: "cam", State: "streaming", Flow: f, Targets: []Target{target}}}}
	}
	monitor.Record(start, sample(0, 5, 0))
	if got := monitor.Current(); got.Healthy() || len(got.Alerts) != 1 || got.Alerts[0].Reason != "first_frame_wait" {
		t.Fatalf("missing initial wait: %+v", got)
	}
	monitor.Record(start.Add(2*time.Second), sample(50, 0, 0))
	got := monitor.Current()
	if !got.Healthy() || got.Sources[0].FPS != 25 || got.Sources[0].Targets[0].Kbps != 200 {
		t.Fatalf("unexpected recovery %+v", got)
	}
	var buf bytes.Buffer
	if err := got.Metrics(&buf); err != nil || !strings.Contains(buf.String(), `streambridge_video_fps{source="cam",direction="input"} 25`) {
		t.Fatal("missing Prometheus sample", err)
	}
	monitor.Record(start.Add(8*time.Second), sample(50, 0, 6))
	if got := monitor.Current(); got.Healthy() || len(got.Alerts) != 1 || got.Alerts[0].Reason != "output_stalled" {
		t.Fatalf("missing post-start gap: %+v", got)
	}
	replace := sample(90, 0, 0)
	replace.Sources[0].Targets[0].Generation++
	monitor.Record(start.Add(9*time.Second), replace)
	if monitor.Current().Sources[0].Targets[0].FPS != 0 {
		t.Fatal("spurious rate after target replacement")
	}
	for i := 10; i <= 140; i++ {
		monitor.Record(start.Add(time.Duration(i)*time.Second), sample(0, 0, 0))
	}
	diag := monitor.Diagnostics()
	if h := diag.Samples; len(h) != 120 || h[0].UptimeSeconds != 21 || h[119].UptimeSeconds != 140 {
		t.Fatal("unexpected history bounds")
	}
	if h := diag.Incident; len(h) < 4 || len(h[2].Alerts) != 1 || h[2].Alerts[0].Reason != "output_stalled" || h[len(h)-1].UptimeSeconds != 38 {
		t.Fatal("incident did not preserve before, alarm and recovery samples")
	}
	path := filepath.Join(t.TempDir(), "history.json")
	for range 2 {
		if err := monitor.WriteHistory(path); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(path); err != nil || !json.Valid(data) {
			t.Fatal("invalid diagnostics", err)
		}
	}
	if err := os.WriteFile(path, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := monitor.WriteHistory(path); err == nil {
		t.Fatal("overwrote unrelated file")
	}
}

func TestDiagnosticsAnonymizePlaybackAndHistoryWithoutChangingLiveIDs(t *testing.T) {
	start := time.Now()
	m := NewMonitor(start, 5, nil)
	target := Target{ID: "private-target", DeviceID: "private-device", Filter: "private-filter", State: "retrying"}
	call := Playback{ID: 1, Source: "private-camera", Target: target.ID, Stage: "streaming", ExternalDecode: "unknown", FirstVideoMS: new(int64)}
	m.Record(start, Snapshot{Running: true, Playbacks: []Playback{call},
		Sources: []Source{{ID: call.Source, Targets: []Target{target}}}})
	for range 2 {
		report := m.Diagnostics()
		data, err := json.Marshal(report)
		if err != nil || bytes.Contains(data, []byte("private-")) || bytes.Count(data, []byte("playbacks")) != 1 || !bytes.Contains(data, []byte("first_video_ms")) {
			t.Fatalf("unsafe or duplicated diagnostic trace: %s, %v", data, err)
		}
		p := report.Playbacks[0]
		a := report.Incident[0].Alerts[0]
		s := report.Samples[0].Sources[0]
		if a.Source != p.Source || a.Target != p.Target || a.Device != s.Targets[0].DeviceID || p.Source != s.ID || p.Target != s.Targets[0].ID {
			t.Fatal("anonymous aliases changed within one report")
		}
		live := m.Current()
		if live.Playbacks[0] != call || !reflect.DeepEqual(live.Sources[0].Targets[0], target) || live.Alerts[0].Device != target.DeviceID {
			t.Fatal("diagnostic export modified live status")
		}
	}
}

func TestHealthScoreReflectsStateAndAlerts(t *testing.T) {
	start := time.Now()
	m := NewMonitor(start, 5, nil)
	good := Snapshot{Running: true, Sources: []Source{{ID: "cam", State: "streaming", Targets: []Target{{ID: "gb", State: "registered"}}}}}
	m.Record(start, good)
	if got := m.Current().HealthScore; got != 100 {
		t.Fatalf("healthy score = %d, want 100", got)
	}
	bad := good
	bad.Sources = []Source{{ID: "cam", State: "retrying", Targets: []Target{{ID: "gb", State: "retrying"}}}}
	m.Record(start.Add(time.Second), bad)
	got := m.Current()
	if got.HealthScore >= 100 || got.HealthScore <= 0 || got.Score() != got.HealthScore {
		t.Fatalf("degraded score = %d, snapshot score = %d", got.HealthScore, got.Score())
	}
	if !strings.Contains(metricText(t, got), "streambridge_health_score ") {
		t.Fatal("health score missing from metrics")
	}
	encoded, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(encoded), "\"health_score\":"+strconv.Itoa(got.HealthScore)) {
		t.Fatalf("sampled health score missing from JSON: %s, %v", encoded, err)
	}
	if (Snapshot{}).Score() != 0 {
		t.Fatal("stopped gateway did not score zero")
	}
}

func TestMetricsExposeRejectedOversizedAccessUnits(t *testing.T) {
	snapshot := Snapshot{Running: true, Sources: []Source{{ID: "camera", OversizedAccessUnits: 2}}}
	if metrics := metricText(t, snapshot); !strings.Contains(metrics, "streambridge_rejected_oversized_access_units_total{source=\"camera\",direction=\"input\"} 2") {
		t.Fatalf("missing rejected access-unit counter: %s", metrics)
	}
}

func TestMetricsExposeActiveQueueBranches(t *testing.T) {
	snapshot := Snapshot{Running: true, Sources: []Source{{ID: "camera", Overflows: 3,
		AUQueue: media.QueueStats{PeakBytes: 1200, ByteOverflows: 3, DroppedVideo: 5}}}}
	metrics := metricText(t, snapshot)
	for _, sample := range []string{
		`streambridge_queue_overflows_total{source="camera",direction="input"} 3`,
		`streambridge_branch_queue_peak_bytes{source="camera",direction="input",branch="au"} 1200`,
		`streambridge_branch_queue_byte_overflows_total{source="camera",direction="input",branch="au"} 3`,
		`streambridge_branch_queue_dropped_video_total{source="camera",direction="input",branch="au"} 5`,
	} {
		if !strings.Contains(metrics, sample) {
			t.Fatalf("missing queue metric %s", sample)
		}
	}
	if strings.Contains(metrics, `branch="ps"`) {
		t.Fatal("empty branch created metrics")
	}
}

func metricText(t *testing.T, snapshot Snapshot) string {
	t.Helper()
	var out bytes.Buffer
	if err := snapshot.Metrics(&out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
