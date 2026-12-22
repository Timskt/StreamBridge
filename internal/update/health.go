package update

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"streambridge/internal/status"
)

// The gateway publishes one sample per second, replacing its diagnostics
// file every ten seconds. Read only the rolling samples, not old incidents.
func (g *ServiceCheck) health(started time.Time, expected []int) ([]int, error) {
	const maxSize = 32 << 20
	info, err := os.Lstat(g.DiagnosticsFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, errors.New("diagnostics file missing, unsafe or larger than 32 MiB")
	}
	if info.ModTime().Before(started) {
		return nil, errors.New("waiting for fresh diagnostics after restart")
	}
	f, err := os.Open(g.DiagnosticsFile)
	if err != nil {
		return nil, errors.New("unable to read diagnostics file")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return nil, errors.New("diagnostics changed while opening; retry")
	}
	// Read a single bounded buffer. The service publishes by atomic rename.
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, errors.New("failed to read bounded diagnostics report")
	}
	var report struct {
		Format  string
		Samples []status.Sample
	}
	if json.Unmarshal(data, &report) != nil || report.Format != "streambridge/diagnostics-1" || len(report.Samples) == 0 || len(report.Samples) > 120 {
		return nil, errors.New("invalid StreamBridge diagnostics report")
	}
	return g.evaluate(report.Samples, started, time.Now(), expected)
}

// Diagnostics aliases are report-local. Compare the ordered shape from
// the baseline and require stable identities within this report only.
func (g *ServiceCheck) evaluate(samples []status.Sample, started, now time.Time, expected []int) ([]int, error) {
	last := samples[len(samples)-1]
	if last.Time.After(now) || now.Sub(last.Time) > 15*time.Second || last.Time.Before(started) {
		return nil, errors.New("stale service diagnostics")
	}
	if len(last.Sources) == 0 || expected != nil && len(last.Sources) != len(expected) {
		return nil, errors.New("missing or changed input count")
	}
	shape := make([]int, len(last.Sources))
	for i, source := range last.Sources {
		shape[i] = len(source.Targets)
		if expected != nil && shape[i] != expected[i] {
			return nil, errors.New("changed registration target count")
		}
	}
	for i := len(samples) - 1; i >= 0; i-- {
		s := samples[i]
		if s.Time.Before(started) || s.Time.IsZero() || !s.Running || len(s.Sources) != len(shape) {
			return nil, errors.New("waiting for continuous service health")
		}
		if i+1 < len(samples) {
			gap := samples[i+1].Time.Sub(s.Time)
			if gap <= 0 || gap > 2500*time.Millisecond || samples[i+1].UptimeSeconds < s.UptimeSeconds {
				return nil, errors.New("service restarted or diagnostics sampling interrupted")
			}
		}
		for j, source := range s.Sources {
			end := last.Sources[j]
			if source.ID == "" || source.ID != end.ID || len(source.Targets) != shape[j] || source.State != end.State {
				return nil, errors.New("input or registration set changed during observation")
			}
			for _, target := range source.Targets {
				if target.State != "registered" && target.State != "scheduled" {
					return nil, errors.New("GB registration incomplete")
				}
			}
			if source.State == "streaming" {
				if source.LastFrameSeconds < 0 || source.VideoFrames == 0 {
					return nil, errors.New("input has no video frames")
				}
				if i+1 < len(samples) && source.VideoFrames > samples[i+1].Sources[j].VideoFrames {
					return nil, errors.New("input video frame count reset")
				}
			}
		}
		if !s.Healthy() {
			return nil, errors.New("service unhealthy or reporting alerts")
		}
		if last.Time.Sub(s.Time) < g.Window {
			continue
		}
		flowing := false
		for j, source := range last.Sources {
			if source.State == "streaming" {
				if source.VideoFrames <= s.Sources[j].VideoFrames {
					return nil, errors.New("input video frame count stalled")
				}
				flowing = true
			}
		}
		if g.RequireVideo && !flowing {
			return nil, errors.New("waiting for an active video input")
		}
		return shape, nil
	}
	return nil, errors.New("insufficient fresh service samples")
}
