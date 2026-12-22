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
	MemoryLimitMiB int     `json:"memory_limit_mib"`
	MaxProcs       int     `json:"max_procs"`
	LiveHeapMiB    float64 `json:"live_heap_mib"`
	RuntimeSysMiB  float64 `json:"runtime_sys_mib"`
	Goroutines     int     `json:"goroutines"`
	RSSMiB         float64 `json:"rss_mib,omitempty"`
	OpenFDs        int     `json:"open_fds,omitempty"`
	Handles        uint32  `json:"handles,omitempty"`
}

// Multiple status clients share one on-demand sample per second. Use a
// separate lock so OS queries never hold the gateway's configuration lock.
type resourceCache struct {
	mu      sync.Mutex
	sampled time.Time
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

	// These correspond to HeapAlloc and Sys without a ReadMemStats pause.
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/gc/gomemlimit:bytes"},
	}
	metrics.Read(samples)
	status := ResourceStatus{
		MaxProcs:      runtime.GOMAXPROCS(0),
		LiveHeapMiB:   float64(samples[0].Value.Uint64()) / bytesPerMiB,
		RuntimeSysMiB: float64(samples[1].Value.Uint64()) / bytesPerMiB,
		Goroutines:    runtime.NumGoroutine(),
	}
	if limit := samples[2].Value.Uint64(); limit != math.MaxInt64 && limit/bytesPerMiB <= math.MaxInt {
		status.MemoryLimitMiB = int(limit / bytesPerMiB)
	}
	readProcessResources(&status)
	cache.status = status
	cache.sampled = time.Now()
	return status
}
