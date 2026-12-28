package status

import (
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"
)

// A sample owns the slices returned by Manager.Snapshot. Published samples
// are immutable, so exports need only copy the outer slice under the lock.
type Sample struct {
	Time time.Time `json:"time"`
	Snapshot
}

type Monitor struct {
	mu           sync.RWMutex
	start        time.Time
	stallSeconds int64
	logger       *slog.Logger
	history      window
	incident     window
	playbacks    []Playback
	captureUntil time.Time
}

func NewMonitor(start time.Time, stallSeconds int64, logger *slog.Logger) *Monitor {
	if stallSeconds <= 0 {
		stallSeconds = 5
	}
	return &Monitor{start: start, stallSeconds: stallSeconds, logger: logger}
}

func (m *Monitor) Current() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.history.samples) == 0 {
		return Snapshot{}
	}
	current := m.history.samples[len(m.history.samples)-1].Snapshot
	current.Playbacks = m.playbacks
	return current
}

type Diagnostics struct {
	Format    string     `json:"format"`
	Samples   []Sample   `json:"samples"`
	Incident  []Sample   `json:"incident,omitempty"`
	Playbacks []Playback `json:"playbacks,omitempty"`
}

func (m *Monitor) Diagnostics() Diagnostics {
	m.mu.RLock()
	report := Diagnostics{Format: diagnosticsFormat, Samples: slices.Clone(m.history.samples),
		Incident: slices.Clone(m.incident.samples), Playbacks: slices.Clone(m.playbacks)}
	m.mu.RUnlock()
	report.anonymize()
	return report
}

func (f *Flow) rates(old Flow, elapsed float64) {
	if elapsed <= 0 || f.VideoFrames < old.VideoFrames || f.Bytes < old.Bytes || f.Generation != old.Generation {
		return
	}
	f.FPS = math.Round(float64(f.VideoFrames-old.VideoFrames)*10/elapsed) / 10
	f.Kbps = math.Round(float64(f.Bytes-old.Bytes)*8/100/elapsed) / 10
}

type window struct {
	samples []Sample
	rows    int
}

// Bound memory on high-density gateways, retaining at least the latest sample.
func (w *window) push(s Sample, limit int) {
	w.samples = append(w.samples, s)
	w.rows += s.rows()
	for len(w.samples) > 1 && (len(w.samples) > limit || w.rows > 16384) {
		w.rows -= w.samples[0].rows()
		w.samples[0] = Sample{}
		w.samples = w.samples[1:]
	}
}

func (s Sample) rows() int {
	n := len(s.Sources)
	for _, source := range s.Sources {
		n += len(source.Targets)
	}
	return n
}

func (m *Monitor) measure(previous Sample, current *Sample) {
	elapsed := current.Time.Sub(previous.Time).Seconds()
	// The previous sample is immutable while we compute deltas. Index its
	// rows without copying every branch's queue counters for each sample.
	inputs := make(map[string]*Source, len(previous.Sources))
	outputs := make(map[uint64]Flow)
	for i := range previous.Sources {
		s := &previous.Sources[i]
		inputs[s.ID] = s
		for _, t := range s.Targets {
			outputs[t.Generation] = t.Flow
		}
	}
	for i := range current.Sources {
		s := &current.Sources[i]
		alert := func(target *Target, reason string) {
			a := Alert{Source: s.ID, Reason: reason}
			if target != nil {
				a.Target, a.Device = target.ID, target.DeviceID
			}
			current.Alerts = append(current.Alerts, a)
		}
		if last, ok := inputs[s.ID]; ok && last.Generation == s.Generation {
			s.rates(last.Flow, elapsed)
			if s.Overflows > last.Overflows {
				alert(nil, "queue_overflow")
			}
			if s.LostPackets > last.LostPackets {
				alert(nil, "packet_loss")
			}
		}
		switch s.State {
		case "retrying":
			alert(nil, "input_retry")
		case "streaming":
			if s.LastFrameSeconds >= m.stallSeconds {
				alert(nil, "input_stalled")
			}
		case "waiting_keyframe":
			if s.ConnectedSeconds >= m.stallSeconds && (s.LastFrameSeconds < 0 || s.LastFrameSeconds >= m.stallSeconds) {
				alert(nil, "keyframe_wait")
			}
		}
		for j := range s.Targets {
			t := &s.Targets[j]
			if t.Filter != "" && t.FilterFPS == 0 {
				t.FilterFPS = int(math.Round(s.FPS))
			}
			if last, ok := outputs[t.Generation]; ok {
				t.rates(last, elapsed)
			}
			if t.State == "retrying" {
				alert(t, "registration_retry")
			}
			if t.FirstFrameWait >= m.stallSeconds {
				alert(t, "first_frame_wait")
			}
			if t.VideoGap >= m.stallSeconds {
				alert(t, "output_stalled")
			}
		}
	}
}

func (m *Monitor) Record(now time.Time, current Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	history := m.history.samples
	var previous Sample
	if len(history) > 0 {
		previous = history[len(history)-1]
	}
	current.UptimeSeconds = max(0, int64(now.Sub(m.start)/time.Second))
	// The INVITE ring already includes completed calls. Store it once, not
	// in every per-second history or incident sample.
	m.playbacks = current.Playbacks
	current.Playbacks = nil
	sample := Sample{Time: now, Snapshot: current}
	m.measure(previous, &sample)
	sample.HealthScore = sample.Snapshot.Score()
	if m.transitions(previous.Alerts, sample.Alerts) {
		// Keep at most one incident. References to immutable samples avoid
		// duplicating the source and target arrays during an outage.
		m.incident = window{}
		for _, s := range history[max(0, len(history)-30):] {
			m.incident.push(s, 61)
		}
		m.captureUntil = now.Add(30 * time.Second)
	}
	if !now.After(m.captureUntil) {
		m.incident.push(sample, 61)
	}
	m.history.push(sample, 120)
}

func (m *Monitor) transitions(previous, current []Alert) bool {
	if len(previous) == 0 && len(current) == 0 {
		return false
	}
	started := false
	active := make(map[Alert]bool, len(previous))
	for _, a := range previous {
		active[a] = true
	}
	for _, a := range current {
		if !active[a] {
			started = true
			if m.logger != nil {
				m.logger.Warn("gateway alert", "source", a.Source, "target", a.Target, "device", a.Device, "reason", a.Reason)
			}
		}
		delete(active, a)
	}
	if m.logger != nil {
		for a := range active {
			m.logger.Info("gateway alert cleared", "source", a.Source, "target", a.Target, "device", a.Device, "reason", a.Reason)
		}
	}
	return started
}
