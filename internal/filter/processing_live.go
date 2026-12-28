//go:build !lite && !liteweb

package filter

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/media"
)

// Processing is shared by consecutive workers of one variant. Sampling is
// demand-driven and serialized with PID changes, never with the frame path.
type Processing struct {
	input, output, skipped atomic.Uint64
	latency, gap           atomic.Int64
	lastOutput             time.Time // only the current worker writes this
	mu                     sync.Mutex
	state                  string
	pid                    int
	starts                 uint64
	adaptive               bool
	queue                  media.QueueMonitor
	retired                media.QueueStats
	sample                 processingSample
}

type processingSample struct {
	at            time.Time
	input, output uint64
	inputFPS      float64
	outputFPS     float64
	cpuTime       time.Duration
	cpuPercent    *float64
	rssMiB        float64
}

func (p *Processing) transition(state string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.state = state
	if state == "idle" {
		p.lastOutput = time.Time{}
		p.latency.Store(0)
	}
	p.mu.Unlock()
}

// Called only when replacing a stopped subscription. A stopped monitor has
// final counters and zero depth, and cannot retain a source or a payload.
func (p *Processing) bind(monitor media.QueueMonitor) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.retired.Accumulate(p.queue.QueueStats())
	p.queue = monitor
	p.mu.Unlock()
}

func (p *Processing) started(pid int, adaptive bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.starts++
	p.pid, p.adaptive, p.state = pid, adaptive, "encoding"
	p.sample = processingSample{}
	p.mu.Unlock()
}

func (p *Processing) stopped() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.pid, p.state, p.adaptive = 0, "waiting_keyframe", false
	p.sample = processingSample{}
	p.mu.Unlock()
}

func (p *Processing) published(received, now time.Time, skipped int) {
	if p == nil {
		return
	}
	if !p.lastOutput.IsZero() {
		if gap := now.Sub(p.lastOutput).Milliseconds(); gap > p.gap.Load() {
			p.gap.Store(gap)
		}
	}
	p.lastOutput = now
	p.latency.Store(max(0, now.Sub(received).Milliseconds()))
	if skipped > 0 {
		p.skipped.Add(uint64(skipped))
	}
	p.output.Add(1)
}

func (p *Processing) Snapshot() ProcessingStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := ProcessingStatus{
		State: p.state, Starts: p.starts, PID: p.pid, Adaptive: p.adaptive,
		InputFrames: p.input.Load(), OutputFrames: p.output.Load(), SkippedFrames: p.skipped.Load(),
		LatencyMS: p.latency.Load(), MaxGapMS: p.gap.Load(), InputQueue: p.retired,
	}
	if s.State == "" {
		s.State = "idle"
	}
	s.InputQueue.Accumulate(p.queue.QueueStats())
	if p.pid == 0 {
		return s
	}
	now := time.Now()
	if old := p.sample; old.at.IsZero() || now.Sub(old.at) >= time.Second {
		cpu, rss := childResources(p.pid)
		p.sample = processingSample{at: now, input: s.InputFrames, output: s.OutputFrames, cpuTime: cpu, rssMiB: rss}
		if !old.at.IsZero() {
			seconds := now.Sub(old.at).Seconds()
			p.sample.inputFPS = math.Round(float64(s.InputFrames-old.input)*10/seconds) / 10
			p.sample.outputFPS = math.Round(float64(s.OutputFrames-old.output)*10/seconds) / 10
			if old.cpuTime >= 0 && cpu >= old.cpuTime {
				p.sample.cpuPercent = new(math.Round((cpu-old.cpuTime).Seconds()*1000/seconds) / 10)
			}
		}
	}
	s.InputFPS, s.OutputFPS = p.sample.inputFPS, p.sample.outputFPS
	s.CPUPercent, s.RSSMiB = p.sample.cpuPercent, p.sample.rssMiB
	return s
}
