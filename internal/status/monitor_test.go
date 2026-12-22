package status

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		if live.Playbacks[0] != call || live.Sources[0].Targets[0] != target || live.Alerts[0].Device != target.DeviceID {
			t.Fatal("diagnostic export modified live status")
		}
	}
}
