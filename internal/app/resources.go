package app

import (
	"math"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"

	"streambridge/internal/config"
)

const bytesPerMiB = 1 << 20

// Zero leaves Go's startup settings (including GOMEMLIMIT, GOMAXPROCS and
// automatic CPU quota adjustments) in effect. Changes require a restart.
func applyProcessLimits(cfg *config.Config) {
	if cfg == nil {
		return
	}
	if cfg.MemoryLimitMiB > 0 {
		debug.SetMemoryLimit(int64(cfg.MemoryLimitMiB) * bytesPerMiB)
	}
	if cfg.MaxProcs > 0 {
		runtime.GOMAXPROCS(cfg.MaxProcs)
	}
}

type ResourceStatus struct {
	CPUPercent       *float64 `json:"cpu_percent,omitempty"`
	MemoryLimitMiB   int      `json:"memory_limit_mib"`
	MaxProcs         int      `json:"max_procs"`
	LiveHeapMiB      float64  `json:"live_heap_mib"`
	GCLiveMiB        float64  `json:"gc_live_mib,omitempty"`
	HeapReleasedMiB  float64  `json:"heap_released_mib"`
	PrivateRSSMiB    float64  `json:"private_rss_mib,omitempty"`
	RuntimeSysMiB    float64  `json:"runtime_sys_mib"`
	Goroutines       int      `json:"goroutines"`
	RSSMiB           float64  `json:"rss_mib,omitempty"`
	PrivateMiB       float64  `json:"private_mib,omitempty"`
	OpenFDs          int      `json:"open_fds,omitempty"`
	OpenSockets      int      `json:"open_sockets,omitempty"`
	NetworkEndpoints *int     `json:"network_endpoints,omitempty"`
	Threads          int      `json:"threads,omitempty"`
	Handles          uint32   `json:"handles,omitempty"`
	GCCycles         uint32   `json:"gc_cycles"`
	GCPauseMsTotal   float64  `json:"gc_pause_ms_total"`
}

// Multiple status clients share one on-demand sample per second. Use a
// separate lock so OS queries never hold the gateway's configuration lock.
type resourceCache struct {
	mu      sync.Mutex
	sampled time.Time
	cpuTime time.Duration
	gc      debug.GCStats
	status  ResourceStatus
}

func (g *Gateway) ResourceStatus() ResourceStatus {
	if g == nil {
		return ResourceStatus{}
	}
	cache := &g.resources
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Since(cache.sampled) < time.Second {
		return cache.status
	}

	// Read only the runtime counters used by the dashboard.
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/gc/gomemlimit:bytes"},
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	metrics.Read(samples)
	status := ResourceStatus{
		MaxProcs:        runtime.GOMAXPROCS(0),
		LiveHeapMiB:     float64(samples[0].Value.Uint64()) / bytesPerMiB,
		RuntimeSysMiB:   float64(samples[1].Value.Uint64()) / bytesPerMiB,
		GCLiveMiB:       float64(samples[3].Value.Uint64()) / bytesPerMiB,
		HeapReleasedMiB: float64(samples[4].Value.Uint64()) / bytesPerMiB,
		Goroutines:      runtime.NumGoroutine(),
	}
	// ReadGCStats takes the GC history lock without stopping all application
	// goroutines. Reuse the bounded pause buffers under the sample lock.
	debug.ReadGCStats(&cache.gc)
	status.GCCycles = uint32(cache.gc.NumGC)
	status.GCPauseMsTotal = float64(cache.gc.PauseTotal) / float64(time.Millisecond)
	if limit := samples[2].Value.Uint64(); limit != math.MaxInt64 && limit/bytesPerMiB <= math.MaxInt {
		status.MemoryLimitMiB = int(limit / bytesPerMiB)
	}
	readProcessResources(&status)
	cpu := processCPUTime()
	now := time.Now()
	if !cache.sampled.IsZero() && cache.cpuTime >= 0 && cpu >= cache.cpuTime {
		// A fully occupied core counts as 100%, regardless of host CPU count.
		percent := math.Round(1000*float64(cpu-cache.cpuTime)/float64(now.Sub(cache.sampled))) / 10
		status.CPUPercent = &percent
	}
	cache.cpuTime = cpu
	cache.status = status
	cache.sampled = now
	return status
}
