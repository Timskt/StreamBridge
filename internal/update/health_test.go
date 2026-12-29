package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/status"
)

func serviceSamples(now time.Time) []status.Sample {
	samples := make([]status.Sample, 6)
	for i := range samples {
		samples[i] = status.Sample{Time: now.Add(time.Duration(i-5) * time.Second), Snapshot: status.Snapshot{
			Running: true, UptimeSeconds: int64(i + 1), Sources: []status.Source{{
				ID: "camera", State: "streaming", Flow: status.Flow{VideoFrames: uint64(i + 1)},
				Targets: []status.Target{{ID: "platform", State: "registered"}},
			}},
		}}
	}
	return samples
}

func TestSupervisedHealthRequiresContinuousProgress(t *testing.T) {
	now := time.Now()
	started := now.Add(-10 * time.Second)
	g := ServiceCheck{Window: 5 * time.Second, RequireVideo: true}
	for _, tc := range []struct {
		name   string
		change func([]status.Sample)
		want   string
	}{
		{"healthy", func([]status.Sample) {}, ""},
		{"stopped", func(s []status.Sample) { s[4].Running = false }, "continuous"},
		{"alert", func(s []status.Sample) { s[4].Alerts = []status.Alert{{Reason: "input_stalled"}} }, "alerts"},
		{"registration", func(s []status.Sample) { s[3].Sources[0].Targets[0].State = "retrying" }, "registration"},
		{"target removed", func(s []status.Sample) { s[5].Sources[0].Targets = nil }, "target count"},
		{"zero frames", func(s []status.Sample) { s[5].Sources[0].VideoFrames = 0 }, "no video frames"},
		{"single still", func(s []status.Sample) {
			for i := range s {
				s[i].Sources[0].VideoFrames = 1
			}
		}, "stalled"},
		{"restarted", func(s []status.Sample) { s[4].UptimeSeconds = 0 }, "restarted"},
		{"out of order", func(s []status.Sample) { s[3].Time = s[4].Time }, "sampling"},
		{"future", func(s []status.Sample) { s[5].Time = now.Add(time.Second) }, "stale"},
		{"previous process", func(s []status.Sample) { s[0].Time = started.Add(-time.Second) }, "continuous"},
		{"not streaming", func(s []status.Sample) {
			for i := range s {
				s[i].Sources[0].State = "idle"
			}
		}, "active video"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serviceSamples(now)
			tc.change(s)
			_, err := g.evaluate(s, started, now, []int{1})
			if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
	s := serviceSamples(now)
	g.RequireVideo = false
	for i := range s {
		s[i].Sources[0].State = "idle"
		s[i].Sources[0].VideoFrames = 0
		s[i].Sources[0].Targets[0].State = "scheduled"
	}
	if _, err := g.evaluate(s, started, now, []int{1}); err != nil {
		t.Fatal(err)
	}
	for i := range s {
		s[i].Sources[0].Targets[0].State = "disabled"
	}
	if _, err := g.evaluate(s, started, now, []int{1}); err != nil {
		t.Fatalf("paused GB registration prevented supervised update: %v", err)
	}
	if _, err := g.evaluate(s, started, now.Add(16*time.Second), []int{1}); err == nil {
		t.Fatal("accepted a stale report")
	}
	if _, err := g.evaluate(s[4:], started, now, []int{1}); err == nil {
		t.Fatal("accepted a truncated health window")
	}
}

func TestSupervisedServiceCommandAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "gateway")
	path := filepath.Join(dir, "health history.json")
	if err := os.WriteFile(exe, []byte("temporary"), 0700); err != nil {
		t.Fatal(err)
	}
	monitor := status.NewMonitor(time.Now().Add(-10*time.Second), 5, nil)
	for _, s := range serviceSamples(time.Now()) {
		monitor.Record(s.Time, s.Snapshot)
	}
	if err := monitor.WriteHistory(path); err != nil {
		t.Fatal(err)
	}
	g := ServiceCheck{DiagnosticsFile: path, Window: 5 * time.Second}
	if shape, err := g.health(time.Time{}, nil); err != nil || len(shape) != 1 || shape[0] != 1 {
		t.Fatal("real export rejected", err)
	}
	if _, err := g.health(time.Now().Add(time.Second), []int{1}); err == nil {
		t.Fatal("accepted previous service report")
	}
	for _, argv := range [][]string{{exe, "run", "--diagnostics-file", path}, {exe, "run", "--watch", "--diagnostics-file=" + path}} {
		if err := checkCommand(exe, path, argv); err != nil {
			t.Fatal(err)
		}
	}
	for _, argv := range [][]string{{exe, "run", "--diagnostics-file", exe}, {path, "run", "--diagnostics-file", path}, {exe, "edit", "--diagnostics-file", path}, {exe, "run", "--watch"}} {
		if err := checkCommand(exe, path, argv); err == nil {
			t.Fatal("accepted wrong service")
		}
	}
	if err := os.WriteFile(path, []byte("bad report"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.health(time.Time{}, nil); err == nil {
		t.Fatal("accepted malformed diagnostics")
	}
}
