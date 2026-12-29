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
	HeapFreeMiB      float64  `json:"heap_free_mib"`
	HeapUnusedMiB    float64  `json:"heap_unused_mib"`
	HeapStacksMiB    float64  `json:"heap_stacks_mib"`
	HeapAllocMiBPS   float64  `json:"heap_alloc_mib_per_second,omitempty"`
	GoRetainedMiB    float64  `json:"go_retained_mib"`
	PrivateRSSMiB    float64  `json:"private_rss_mib,omitempty"`
	AnonymousRSSMiB  float64  `json:"anonymous_rss_mib,omitempty"`
	RuntimeSysMiB    float64  `json:"runtime_sys_mib"`
	Goroutines       int      `json:"goroutines"`
	RSSMiB           float64  `json:"rss_mib,omitempty"`
	PeakRSSMiB       float64  `json:"peak_rss_mib,omitempty"`
	PrivateMiB       float64  `json:"private_mib,omitempty"`
	PeakPrivateMiB   float64  `json:"peak_private_mib,omitempty"`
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
	mu         sync.Mutex
	sampled    time.Time
	cpuTime    time.Duration
	allocBytes uint64
	samples    []metrics.Sample
	gc         debug.GCStats
	status     ResourceStatus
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

	// Allocate the runtime sample vector only once, on the first status
	// request. Neither the vector nor its mutable values escape this lock.
	const (
		heapObjects = iota
		runtimeTotal
		memoryLimit
		gcLive
		heapReleased
		heapFree
		heapUnused
		heapStacks
		heapAllocs
	)
	if cache.samples == nil {
		cache.samples = []metrics.Sample{
			heapObjects:  {Name: "/memory/classes/heap/objects:bytes"},
			runtimeTotal: {Name: "/memory/classes/total:bytes"},
			memoryLimit:  {Name: "/gc/gomemlimit:bytes"},
			gcLive:       {Name: "/gc/heap/live:bytes"},
			heapReleased: {Name: "/memory/classes/heap/released:bytes"},
			heapFree:     {Name: "/memory/classes/heap/free:bytes"},
			heapUnused:   {Name: "/memory/classes/heap/unused:bytes"},
			heapStacks:   {Name: "/memory/classes/heap/stacks:bytes"},
			heapAllocs:   {Name: "/gc/heap/allocs:bytes"},
		}
	}
	samples := cache.samples
	metrics.Read(samples)
	bytes := func(i int) uint64 { return samples[i].Value.Uint64() }
	mib := func(i int) float64 { return float64(bytes(i)) / bytesPerMiB }
	status := ResourceStatus{
		MaxProcs:        runtime.GOMAXPROCS(0),
		LiveHeapMiB:     mib(heapObjects),
		RuntimeSysMiB:   mib(runtimeTotal),
		GCLiveMiB:       mib(gcLive),
		HeapReleasedMiB: mib(heapReleased),
		HeapFreeMiB:     mib(heapFree),
		HeapUnusedMiB:   mib(heapUnused),
		HeapStacksMiB:   mib(heapStacks),
		GoRetainedMiB:   mib(runtimeTotal) - mib(heapReleased),
		Goroutines:      runtime.NumGoroutine(),
	}
	// ReadGCStats takes the GC history lock without stopping all application
	// goroutines. Reuse the bounded pause buffers under the sample lock.
	debug.ReadGCStats(&cache.gc)
	status.GCCycles = uint32(cache.gc.NumGC)
	status.GCPauseMsTotal = float64(cache.gc.PauseTotal) / float64(time.Millisecond)
	if limit := bytes(memoryLimit); limit != math.MaxInt64 && limit/bytesPerMiB <= math.MaxInt {
		status.MemoryLimitMiB = int(limit / bytesPerMiB)
	}
	cpu := readProcessResources(&status)
	// The kernel high-water mark can lag statm on Linux. Also preserve all
	// current residency samples, without an additional OS query.
	status.PeakRSSMiB = max(status.PeakRSSMiB, status.RSSMiB, cache.status.PeakRSSMiB)
	now := time.Now()
	if allocated := bytes(heapAllocs); !cache.sampled.IsZero() && allocated >= cache.allocBytes {
		status.HeapAllocMiBPS = float64(allocated-cache.allocBytes) / bytesPerMiB / now.Sub(cache.sampled).Seconds()
	}
	if !cache.sampled.IsZero() && cache.cpuTime >= 0 && cpu >= cache.cpuTime {
		// A fully occupied core counts as 100%, regardless of host CPU count.
		percent := math.Round(1000*float64(cpu-cache.cpuTime)/float64(now.Sub(cache.sampled))) / 10
		status.CPUPercent = &percent
	}
	cache.cpuTime = cpu
	cache.allocBytes = bytes(heapAllocs)
	cache.status = status
	cache.sampled = now
	return status
}
