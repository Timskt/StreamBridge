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
	mu            sync.RWMutex
	start         time.Time
	stallSeconds  int64
	logger        *slog.Logger
	history       window
	incident      window
	playbacks     []Playback
	encoders      []EncodingSample
	mediaWindow   *MediaWindow
	measureWindow bool
	captureUntil  time.Time
}

func NewMonitor(start time.Time, stallSeconds int64, logger *slog.Logger) *Monitor {
	if stallSeconds <= 0 {
		stallSeconds = 5
	}
	return &Monitor{start: start, stallSeconds: stallSeconds, logger: logger}
}

// EnableMediaWindow is called before the monitor starts serving the Web UI.
func (m *Monitor) EnableMediaWindow() { m.measureWindow = true }

func (m *Monitor) MediaWindowEnabled() bool { return m.measureWindow }

func (m *Monitor) Current() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.history.size == 0 {
		return Snapshot{}
	}
	current := m.history.at(m.history.size - 1).Snapshot
	current.Playbacks = m.playbacks
	current.MediaWindow = m.mediaWindow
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
	if f.VideoFrames < old.VideoFrames || f.Bytes < old.Bytes || f.Generation != old.Generation {
		return
	}
	f.sampleRates(f.VideoFrames-old.VideoFrames, f.Bytes-old.Bytes, elapsed)
}

func (f *Flow) sampleRates(frames, bytes uint64, elapsed float64) {
	if elapsed <= 0 {
		return
	}
	f.FPS = math.Round(float64(frames)*10/elapsed) / 10
	f.Kbps = math.Round(float64(bytes)*8/100/elapsed) / 10
	f.RateSampled = true
}

func (t *Target) rates(old *Target, elapsed float64) {
	a, b := t.PlaybackSample, old.PlaybackSample
	// With no new ACK and the same session count, the confirmed set could
	// not have changed. Each retained call starts producing pictures at
	// most once. Compare its aggregate only across complete sample windows.
	if t.Generation != old.Generation || t.Confirmed != old.Confirmed || t.Sessions != old.Sessions ||
		a.Producing == 0 || a.Producing != b.Producing || a.VideoFrames < b.VideoFrames || a.Bytes < b.Bytes {
		return
	}
	t.Flow.sampleRates(a.VideoFrames-b.VideoFrames, a.Bytes-b.Bytes, elapsed)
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

func indexSources(sources []Source) map[string]*Source {
	index := make(map[string]*Source, len(sources))
	for i := range sources {
		index[sources[i].ID] = &sources[i]
	}
	return index
}

func indexTargets(sources []Source) map[uint64]*Target {
	index := make(map[uint64]*Target)
	for _, source := range sources {
		for i := range source.Targets {
			index[source.Targets[i].Generation] = &source.Targets[i]
		}
	}
	return index
}

func (m *Monitor) measure(previous Sample, current *Sample) {
	elapsed := current.Time.Sub(previous.Time).Seconds()
	// Snapshots are stable in configuration order between reloads. Pair
	// adjacent samples by position after checking their identities. A local
	// lookup map is only needed where the old row moved or disappeared.
	var inputs map[string]*Source
	var outputs map[uint64]*Target
	for i := range current.Sources {
		s := &current.Sources[i]
		var last *Source
		if i < len(previous.Sources) && previous.Sources[i].ID == s.ID {
			last = &previous.Sources[i]
		} else if len(previous.Sources) > 0 {
			if inputs == nil {
				inputs = indexSources(previous.Sources)
			}
			last = inputs[s.ID]
		}
		alert := func(target *Target, reason string) {
			a := Alert{Source: s.ID, Reason: reason}
			if target != nil {
				a.Target, a.Device = target.ID, target.DeviceID
			}
			current.Alerts = append(current.Alerts, a)
		}
		if last != nil && last.Generation == s.Generation {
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
			if last != nil && j < len(last.Targets) && t.Generation != 0 && last.Targets[j].Generation == t.Generation {
				t.rates(&last.Targets[j], elapsed)
			} else if len(previous.Sources) > 0 {
				if outputs == nil {
					outputs = indexTargets(previous.Sources)
				}
				if prev := outputs[t.Generation]; prev != nil {
					t.rates(prev, elapsed)
				}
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
	if m.measureWindow {
		m.mediaWindow = m.measureMedia(previous, now, current)
		m.encoders = current.EncodingSamples
	}
	current.EncodingSamples = nil
	current.MediaWindow = nil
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
