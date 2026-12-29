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

const (
	historySize  = 120
	incidentSize = 61
	windowRows   = 16384
)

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
	if m.history.size == 0 {
		return Snapshot{}
	}
	current := m.history.at(m.history.size - 1).Snapshot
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
	report := Diagnostics{Format: diagnosticsFormat, Samples: m.history.copy(),
		Incident: m.incident.copy(), Playbacks: slices.Clone(m.playbacks)}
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
	entries    []windowEntry
	head, size int
	rows       int
}

type windowEntry struct {
	sample Sample
	rows   int
}

// Bound memory on high-density gateways, retaining at least the latest sample.
func (w *window) push(s Sample, limit int) {
	if w.entries == nil {
		w.entries = make([]windowEntry, limit)
	}
	rows := s.rows()
	for w.size > 0 && (w.size == len(w.entries) || w.rows+rows > windowRows) {
		w.rows -= w.entries[w.head].rows
		w.entries[w.head] = windowEntry{}
		w.head = (w.head + 1) % len(w.entries)
		w.size--
	}
	w.entries[(w.head+w.size)%len(w.entries)] = windowEntry{sample: s, rows: rows}
	w.rows += rows
	w.size++
}

func (w *window) at(i int) Sample {
	return w.entries[(w.head+i)%len(w.entries)].sample
}

func (w *window) copy() []Sample {
	if w.size == 0 {
		return nil
	}
	samples := make([]Sample, w.size)
	for i := range samples {
		samples[i] = w.at(i)
	}
	return samples
}

func (w *window) reset() {
	clear(w.entries)
	w.head, w.size, w.rows = 0, 0, 0
}

func (s Sample) rows() int {
	n := len(s.Sources)
	for _, source := range s.Sources {
		n += len(source.Targets) + len(source.VirtualChannels)
		for _, channel := range source.VirtualChannels {
			n += len(channel.Targets)
		}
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
			if t.State == "disabled" || t.State == "scheduled" {
				continue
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
	var previous Sample
	if m.history.size > 0 {
		previous = m.history.at(m.history.size - 1)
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
		m.incident.reset()
		for i := max(0, m.history.size-30); i < m.history.size; i++ {
			m.incident.push(m.history.at(i), incidentSize)
		}
		m.captureUntil = now.Add(30 * time.Second)
	}
	if !now.After(m.captureUntil) {
		m.incident.push(sample, incidentSize)
	}
	m.history.push(sample, historySize)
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
