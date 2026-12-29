//go:build !lite && !liteweb

package filter

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

// Processing is shared by consecutive workers of one variant. Sampling is
// demand-driven and serialized with PID changes and first frame timing.
type Processing struct {
	input, output, skipped atomic.Uint64
	latency, gap           atomic.Int64
	lastOutput             time.Time // only the current worker writes this
	mu                     sync.Mutex
	state                  string
	pid                    int
	starts                 uint64
	videoEpoch             uint64
	videoCompleted         bool
	appearanceWake         chan<- struct{}
	adaptive               bool
	queue                  media.QueueMonitor
	retired                media.QueueStats
	sample                 processingSample
	activityAt             time.Time
	activityOutput         uint64
	activityFPS            float64
	waitingAt, keyframeAt  time.Time
	launchedAt, firstAt    time.Time
	peakStartupMS          int64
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
	if state == "waiting_keyframe" {
		p.beginWait(time.Now())
	}
	if state == "idle" {
		p.lastOutput = time.Time{}
		p.latency.Store(0)
	}
	p.signalAppearance()
	p.mu.Unlock()
}

// Caller holds mu. Reset on each new wait, including a mid-stream recovery.
func (p *Processing) beginWait(now time.Time) {
	p.waitingAt = now
	p.keyframeAt, p.launchedAt, p.firstAt = time.Time{}, time.Time{}, time.Time{}
}

func (p *Processing) keyframe() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.keyframeAt = time.Now()
	p.mu.Unlock()
}

func (p *Processing) startupStatus() *StartupStatus {
	if p.waitingAt.IsZero() {
		return nil
	}
	result := &StartupStatus{PeakMS: p.peakStartupMS}
	if !p.keyframeAt.IsZero() {
		result.KeyframeMS = new(p.keyframeAt.Sub(p.waitingAt).Milliseconds())
	}
	if !p.launchedAt.IsZero() {
		result.LaunchMS = new(p.launchedAt.Sub(p.keyframeAt).Milliseconds())
	}
	if !p.firstAt.IsZero() {
		result.OutputMS = new(p.firstAt.Sub(p.launchedAt).Milliseconds())
		result.TotalMS = new(p.firstAt.Sub(p.waitingAt).Milliseconds())
	}
	return result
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
	p.launchedAt = time.Now()
	p.activityAt, p.activityOutput, p.activityFPS = p.launchedAt, p.output.Load(), 0
	p.latency.Store(0)
	p.pid, p.adaptive, p.state = pid, adaptive, "encoding"
	p.sample = processingSample{}
	p.signalAppearance()
	p.mu.Unlock()
}

func (p *Processing) stopped(recovering bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.pid, p.state, p.adaptive = 0, "waiting_keyframe", false
	if recovering {
		p.beginWait(time.Now())
	}
	p.sample = processingSample{}
	p.signalAppearance()
	p.mu.Unlock()
}

// WatchAppearance delivers coalesced state edges. The receiver may wait on
// the gateway lock while the encoder is being replaced, so sends never block.
func (p *Processing) WatchAppearance(wake chan<- struct{}) {
	p.mu.Lock()
	p.appearanceWake = wake
	p.signalAppearance()
	p.mu.Unlock()
}

func (p *Processing) signalAppearance() {
	select {
	case p.appearanceWake <- struct{}{}:
	default:
	}
}

// RenderState snapshots admission and first-frame state without sampling the
// child process. It describes the current worker after a render change.
func (p *Processing) RenderState() (state string, firstFrame bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, p.state == "encoding" && !p.firstAt.IsZero()
}

// VideoProgress belongs to one appearance activation. Preserve completion
// through encoder recovery while ignoring output from previous activations.
func (p *Processing) VideoProgress(epoch uint64) (started, completed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	started = epoch != 0 && epoch == p.videoEpoch
	return started, started && p.videoCompleted
}

func (p *Processing) reportVideo(epoch uint64, completed bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if epoch != p.videoEpoch {
		p.videoEpoch, p.videoCompleted = epoch, completed
		p.signalAppearance()
	} else if completed && !p.videoCompleted {
		p.videoCompleted = true
		p.signalAppearance()
	}
}

func (p *Processing) published(received, now time.Time, skipped int, first bool) {
	if p == nil {
		return
	}
	if first {
		p.mu.Lock()
		p.firstAt = now
		p.peakStartupMS = max(p.peakStartupMS, now.Sub(p.waitingAt).Milliseconds())
		p.mu.Unlock()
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
		Startup: p.startupStatus(),
		State:   p.state, Starts: p.starts, PID: p.pid, Adaptive: p.adaptive,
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
		cpu, rss := ffmpeginfo.ChildResources(p.pid)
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

// Activity samples the output counter independently of CPU/RSS collection.
func (p *Processing) Activity() (string, float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pid == 0 {
		return p.state, 0
	}
	now := time.Now()
	if elapsed := now.Sub(p.activityAt); elapsed >= time.Second {
		frames := p.output.Load()
		p.activityFPS = math.Round(float64(frames-p.activityOutput)*10/elapsed.Seconds()) / 10
		p.activityAt, p.activityOutput = now, frames
	}
	return p.state, p.activityFPS
}
