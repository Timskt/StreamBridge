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

func TestSignalingMetricsAreScopedToTheirTarget(t *testing.T) {
	counts := &GBSignaling{
		Registrations: 8, RegistrationFailures: 2,
		Keepalives: 15, KeepaliveFailures: 3, LastKeepaliveUnix: 1700000000,
		CatalogQueries: 7, CatalogResponses: 6, CatalogFailures: 1,
	}
	snapshot := Snapshot{Sources: []Source{{ID: "cam", Targets: []Target{
		{ID: "main", DeviceID: "a"}, {ID: "main", DeviceID: "b", Signaling: counts},
	}}}}
	var buf bytes.Buffer
	if err := snapshot.Metrics(&buf); err != nil {
		t.Fatal(err)
	}
	result := buf.String()
	for name, value := range map[string]string{
		"registrations_total": "8", "registration_failures_total": "2",
		"keepalives_total": "15", "keepalive_failures_total": "3", "last_keepalive_timestamp_seconds": "1700000000",
		"catalog_queries_total": "7", "catalog_responses_total": "6", "catalog_failures_total": "1",
	} {
		metric := "streambridge_" + name + "{"
		if strings.Count(result, metric) != 1 || !strings.Contains(result, metric+`source="cam",direction="output",target="main",device="b",index="1"} `+value+"\n") {
			t.Errorf("wrong sample for %s", name)
		}
	}
}

func TestFirstFrameAndOutputStallAreSeparate(t *testing.T) {
	start := time.Now()
	monitor := NewMonitor(start, 5, nil)
	sample := func(n uint64, wait, gap int64) Snapshot {
		f := Flow{Generation: 1, VideoFrames: n, Bytes: 1000 * n}
		target := Target{ID: "dest", DeviceID: "d1", State: "registered", Sessions: 1, Confirmed: 1, FirstFrameWait: wait, VideoGap: gap, Flow: f}
		if n > 0 {
			target.PlaybackSample = PlaybackSample{VideoFrames: n, Bytes: f.Bytes, Producing: 1}
		}
		return Snapshot{Running: true, Sources: []Source{{ID: "cam", State: "streaming", Flow: f, Targets: []Target{target}}}}
	}
	monitor.Record(start, sample(0, 5, 0))
	if got := monitor.Current(); got.Healthy() || len(got.Alerts) != 1 || got.Alerts[0].Reason != "first_frame_wait" {
		t.Fatalf("missing initial wait: %+v", got)
	}
	monitor.Record(start.Add(2*time.Second), sample(50, 0, 0))
	got := monitor.Current()
	if !got.Healthy() || got.Sources[0].FPS != 25 || got.Sources[0].Targets[0].RateSampled {
		t.Fatalf("unexpected recovery %+v", got)
	}
	monitor.Record(start.Add(3*time.Second), sample(75, 0, 0))
	got = monitor.Current()
	if target := got.Sources[0].Targets[0]; !target.RateSampled || target.FPS != 25 || target.Kbps != 200 {
		t.Fatalf("missing steady output rate: %+v", target)
	}
	var buf bytes.Buffer
	if err := got.Metrics(&buf); err != nil || !strings.Contains(buf.String(), `streambridge_video_fps{source="cam",direction="input"} 25`) ||
		!strings.Contains(buf.String(), `streambridge_rate_sampled{source="cam",direction="output",target="dest",device="d1",index="0"} 1`) {
		t.Fatal("missing Prometheus sample", err)
	}
	monitor.Record(start.Add(9*time.Second), sample(75, 0, 6))
	if got := monitor.Current(); got.Healthy() || len(got.Alerts) != 1 || got.Alerts[0].Reason != "output_stalled" {
		t.Fatalf("missing post-start gap: %+v", got)
	}
	if target := monitor.Current().Sources[0].Targets[0]; !target.RateSampled || target.FPS != 0 || target.Kbps != 0 {
		t.Fatalf("lost measured zero throughput: %+v", target)
	}
	replace := sample(90, 0, 0)
	replace.Sources[0].Targets[0].Generation++
	monitor.Record(start.Add(10*time.Second), replace)
	if target := monitor.Current().Sources[0].Targets[0]; target.RateSampled || target.FPS != 0 {
		t.Fatal("spurious rate after target replacement")
	}
	for i := 11; i <= 140; i++ {
		monitor.Record(start.Add(time.Duration(i)*time.Second), sample(0, 0, 0))
	}
	diag := monitor.Diagnostics()
	if h := diag.Samples; len(h) != 120 || h[0].UptimeSeconds != 21 || h[119].UptimeSeconds != 140 {
		t.Fatal("unexpected history bounds")
	}
	if h := diag.Incident; len(h) < 5 || len(h[3].Alerts) != 1 || h[3].Alerts[0].Reason != "output_stalled" || h[len(h)-1].UptimeSeconds != 39 {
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
	target.VirtualChannels = []string{"private-view"}
	view := VirtualChannel{ID: "private-view", Name: "private-name", ChannelID: "private-channel", Filter: target.Filter, Targets: []Target{target}}
	call := Playback{ID: 1, Source: "private-camera", Target: target.ID, Stage: "streaming", ExternalDecode: "unknown", FirstVideoMS: new(int64)}
	m.Record(start, Snapshot{Running: true, Playbacks: []Playback{call},
		Sources: []Source{{ID: call.Source, Targets: []Target{target}, VirtualChannels: []VirtualChannel{view}}}})
	for range 2 {
		report := m.Diagnostics()
		data, err := json.Marshal(report)
		if err != nil || bytes.Contains(data, []byte("private-")) || bytes.Count(data, []byte("playbacks")) != 1 || !bytes.Contains(data, []byte("first_video_ms")) {
			t.Fatalf("unsafe or duplicated diagnostic trace: %s, %v", data, err)
		}
		p := report.Playbacks[0]
		a := report.Incident[0].Alerts[0]
		s := report.Samples[0].Sources[0]
		v := s.VirtualChannels[0]
		if v.ID != s.Targets[0].VirtualChannels[0] || v.Filter != s.Targets[0].Filter || v.Targets[0].ID != p.Target || m.Current().Sources[0].VirtualChannels[0].ID != "private-view" || target.VirtualChannels[0] != "private-view" {
			t.Fatal("channel alias mismatch or mutation of live state")
		}
		if a.Source != p.Source || a.Target != p.Target || a.Device != s.Targets[0].DeviceID || p.Source != s.ID || p.Target != s.Targets[0].ID {
			t.Fatal("anonymous aliases changed within one report")
		}
		live := m.Current()
		if live.Playbacks[0] != call || !reflect.DeepEqual(live.Sources[0].Targets[0], target) || live.Alerts[0].Device != target.DeviceID {
			t.Fatal("diagnostic export modified live status")
		}
	}
}

func TestHistoryRingBoundsAndIncidentOrder(t *testing.T) {
	var w window
	s := Sample{Snapshot: Snapshot{Sources: []Source{{Targets: []Target{{}}, VirtualChannels: []VirtualChannel{{Targets: []Target{{}, {}}}}}}}}
	if s.rows() != 5 {
		t.Fatal("virtual channel or target omitted from the diagnostic row budget")
	}
	for i := range historySize {
		s.UptimeSeconds = int64(i)
		w.push(s, historySize)
	}
	if allocs := testing.AllocsPerRun(100, func() { w.push(s, historySize) }); allocs != 0 {
		t.Fatalf("steady-state history allocations: %v", allocs)
	}
	// One source with many virtual channels used to count as a single row.
	large := Sample{Snapshot: Snapshot{Sources: []Source{{VirtualChannels: make([]VirtualChannel, windowRows)}}}}
	w.push(large, historySize)
	if w.size != 1 || w.rows != windowRows+1 || len(w.at(0).Sources[0].VirtualChannels) != windowRows {
		t.Fatal("failed to preserve only the latest oversize snapshot")
	}
	w.push(s, historySize)
	if w.size != 1 || w.rows != 5 {
		t.Fatal("failed to evict oversized history")
	}
	for _, slot := range w.entries {
		if slot.rows == 0 && slot.sample.Sources != nil {
			t.Fatal("evicted row kept references alive")
		}
	}
	start := time.Now()
	m := NewMonitor(start, 5, nil)
	for i := range 380 {
		state := "idle"
		if i == 150 || i == 319 {
			state = "retrying"
		}
		m.Record(start.Add(time.Duration(i)*time.Second), Snapshot{Sources: []Source{{ID: "cam", State: state}}})
	}
	diagnostics := m.Diagnostics()
	if len(diagnostics.Incident) != 61 || len(diagnostics.Samples) != 120 || m.Current().UptimeSeconds != 379 {
		t.Fatal("unexpected sample count or latest snapshot after ring wrap")
	}
	for i, sample := range diagnostics.Samples {
		if sample.UptimeSeconds != int64(260+i) {
			t.Fatal("rolling history lost chronological order")
		}
	}
	for i, sample := range diagnostics.Incident {
		if sample.UptimeSeconds != int64(289+i) {
			t.Fatal("incident did not keep the latest 30 pre- and post-alert samples in order")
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

func TestDisabledTargetIsHealthyAndDoesNotReportStalls(t *testing.T) {
	now := time.Now()
	m := NewMonitor(now, 5, nil)
	m.Record(now, Snapshot{Running: true, Sources: []Source{{ID: "cam", State: "idle", Targets: []Target{
		{ID: "paused", State: "disabled", FirstFrameWait: 8, VideoGap: 12},
	}}}})
	got := m.Current()
	if !got.Healthy() || got.HealthScore != 100 || len(got.Alerts) != 0 {
		t.Fatal("a deliberately disabled target raised a health incident")
	}
	if !strings.Contains(metricText(t, got), `streambridge_target_disabled{source="cam",direction="output",target="paused",device="",index="0"} 1`) {
		t.Fatal("disabled target metric is missing")
	}
}

func TestMetricsExposeKeyframeFeedback(t *testing.T) {
	snapshot := Snapshot{Running: true, Sources: []Source{{ID: "camera", KeyframeRequests: 5,
		KeyframeRetries: 4, KeyframeWriteErrors: 1, KeyframeFullRounds: 2}}}
	metrics := metricText(t, snapshot)
	for key, count := range map[string]string{"requests": "5", "retries": "4", "write_errors": "1", "full_rounds": "2"} {
		if !strings.Contains(metrics, "streambridge_keyframe_"+key+"_total{source=\"camera\",direction=\"input\"} "+count+"\n") {
			t.Errorf("missing keyframe metric %s", key)
		}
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

func TestSampleFilterFPSIsImmutable(t *testing.T) {
	now := time.Now()
	m := NewMonitor(now, 5, nil)
	record := func(seconds int, frames uint64, fps int) {
		m.Record(now.Add(time.Duration(seconds)*time.Second), Snapshot{Sources: []Source{{ID: "cam", Flow: Flow{VideoFrames: frames}, Targets: []Target{{Filter: "fixed", FilterFPS: fps}, {Filter: "auto"}, {ID: "raw"}}}}})
	}
	record(0, 0, 12)
	record(1, 25, 12)
	first := m.Current()
	record(2, 55, 15)
	for i, sample := range []Snapshot{first, m.Current(), m.Diagnostics().Samples[1].Snapshot} {
		targets := sample.Sources[0].Targets
		if targets[0].FilterFPS != []int{12, 15, 12}[i] || targets[1].FilterFPS != []int{25, 30, 25}[i] || targets[2].FilterFPS != 0 {
			t.Fatalf("incorrect target FPS in sample %d", i)
		}
	}
}

func TestMonitorRatesFollowIdentityAcrossReorderAndReplacement(t *testing.T) {
	now := time.Now()
	m := NewMonitor(now, 5, nil)
	flow := func(generation, frames uint64) Flow {
		return Flow{Generation: generation, VideoFrames: frames, Bytes: frames * 1000}
	}
	target := func(id string, generation, frames uint64) Target {
		f := flow(generation, frames)
		return Target{ID: id, Flow: f, Sessions: 1, Confirmed: 1,
			PlaybackSample: PlaybackSample{VideoFrames: frames, Bytes: f.Bytes, Producing: 1}}
	}
	m.Record(now, Snapshot{Sources: []Source{
		{ID: "north", Flow: flow(1, 50), Targets: []Target{
			target("primary", 11, 100), target("fallback", 12, 200),
		}},
		{ID: "south", Flow: flow(2, 100), Targets: []Target{target("moved", 13, 300)}},
	}})
	m.Record(now.Add(time.Second), Snapshot{Sources: []Source{
		{ID: "south", Flow: flow(2, 125), Targets: []Target{target("new", 14, 20)}},
		{ID: "north", Flow: flow(3, 80), LostPackets: 40, Targets: []Target{
			target("fallback", 12, 207), target("moved", 13, 309), target("primary", 11, 110),
		}},
		{ID: "new-source", Flow: flow(4, 25)},
	}})
	sample := m.Current()
	south, north, newSource := sample.Sources[0], sample.Sources[1], sample.Sources[2]
	if south.FPS != 25 || south.Kbps != 200 || north.FPS != 0 || newSource.FPS != 0 || len(sample.Alerts) != 0 {
		t.Fatalf("rate or packet loss carried across replacement: %+v", sample)
	}
	if south.Targets[0].FPS != 0 || north.Targets[0].FPS != 7 || north.Targets[1].FPS != 9 || north.Targets[2].FPS != 10 {
		t.Fatalf("target rates assigned by position: south=%+v north=%+v", south.Targets, north.Targets)
	}
	previous := m.Diagnostics().Samples[0]
	if previous.Sources[0].FPS != 0 || previous.Sources[0].Targets[0].VideoFrames != 100 || previous.Sources[1].Targets[0].VideoFrames != 300 {
		t.Fatal("rate sampling modified the preceding history")
	}
}

func BenchmarkMonitorMeasure(b *testing.B) {
	for _, size := range []struct{ sources, targets int }{{1, 0}, {1, 20}, {16, 8}, {128, 16}} {
		b.Run(strconv.Itoa(size.sources)+"x"+strconv.Itoa(size.targets), func(b *testing.B) {
			when := time.Now()
			m := NewMonitor(when, 5, nil)
			before := Sample{Time: when, Snapshot: Snapshot{Sources: make([]Source, size.sources)}}
			after := Sample{Time: when.Add(time.Second), Snapshot: Snapshot{Sources: make([]Source, size.sources)}}
			for i := range before.Sources {
				s := Source{ID: strconv.Itoa(i), State: "streaming", Targets: make([]Target, size.targets)}
				for j := range s.Targets {
					s.Targets[j] = Target{State: "registered", Sessions: 1, Confirmed: 1,
						Flow:           Flow{Generation: NewGeneration(), VideoFrames: 25, Bytes: 1000},
						PlaybackSample: PlaybackSample{VideoFrames: 25, Bytes: 1000, Producing: 1}}
				}
				before.Sources[i] = s
				s.Targets = append([]Target(nil), s.Targets...)
				s.VideoFrames = 50
				for j := range s.Targets {
					s.Targets[j].VideoFrames += 25
					s.Targets[j].Bytes += 1000
					s.Targets[j].PlaybackSample.VideoFrames += 25
					s.Targets[j].PlaybackSample.Bytes += 1000
				}
				after.Sources[i] = s
			}
			m.measure(before, &after)
			if size.targets > 0 && after.Sources[0].Targets[0].FPS != 25 {
				b.Fatal("benchmark omitted active playback rates")
			}
			b.ReportAllocs()
			for b.Loop() {
				m.measure(before, &after)
			}
		})
	}
}
