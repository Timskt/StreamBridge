package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestApplyProcessLimitsAndResourceStatus(t *testing.T) {
	// Go reads both environment variables before tests start. Isolate runtime
	// overrides in a child so the parent keeps its automatic CPU adjustments.
	if os.Getenv("STREAMBRIDGE_TEST_PROCESS_LIMITS") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestApplyProcessLimitsAndResourceStatus$")
		cmd.Env = append(os.Environ(), "STREAMBRIDGE_TEST_PROCESS_LIMITS=1", "GOMAXPROCS=3", "GOMEMLIMIT=80MiB")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("process limit test: %v\n%s", err, out)
		}
		return
	}
	applyProcessLimits(&config.Config{})
	if status := (&Gateway{}).ResourceStatus(); status.MaxProcs != 3 || status.MemoryLimitMiB != 80 {
		t.Fatalf("zero config overrode environment limits: %+v", status)
	}
	configured := &config.Config{MemoryLimitMiB: 96, MaxProcs: 1}
	applyProcessLimits(configured)
	if got := runtime.GOMAXPROCS(0); got != 1 {
		t.Fatalf("GOMAXPROCS=%d, want 1", got)
	}
	if got := debug.SetMemoryLimit(-1); got != 96*1024*1024 {
		t.Fatalf("memory limit=%d bytes, want 96 MiB", got)
	}
	status := (&Gateway{cfg: configured}).ResourceStatus()
	if status.MemoryLimitMiB != 96 || status.MaxProcs != 1 || status.RuntimeSysMiB <= 0 || status.LiveHeapMiB <= 0 || status.Goroutines < 1 {
		t.Fatalf("unexpected resource snapshot %+v", status)
	}
}

func TestResourceStatusProcessCounters(t *testing.T) {
	status := (&Gateway{}).ResourceStatus()
	b, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]float64
	if err := json.Unmarshal(b, &values); err != nil {
		t.Fatal(err)
	}
	for field, supported := range map[string]bool{
		"anonymous_rss_mib": runtime.GOOS == "linux",
		"rss_mib":           runtime.GOOS == "linux" || runtime.GOOS == "windows",
		"peak_rss_mib":      runtime.GOOS == "linux" || runtime.GOOS == "windows" || runtime.GOOS == "darwin",
		"private_mib":       runtime.GOOS == "linux" || runtime.GOOS == "windows",
		"peak_private_mib":  runtime.GOOS == "windows",
		"open_fds":          runtime.GOOS == "linux",
		"threads":           runtime.GOOS == "linux" || runtime.GOOS == "windows",
		"handles":           runtime.GOOS == "windows",
	} {
		value, present := values[field]
		if present != supported || (present && value <= 0) {
			t.Errorf("unexpected %s on %s: %s", field, runtime.GOOS, b)
		}
	}
	if value, present := values["open_sockets"]; present && (runtime.GOOS != "linux" || value <= 0) {
		t.Errorf("unexpected open_sockets on %s: %s", runtime.GOOS, b)
	}
	if status.PeakRSSMiB < status.RSSMiB || status.PeakPrivateMiB > 0 && status.PeakPrivateMiB < status.PrivateMiB {
		t.Fatalf("invalid process memory peak: %+v", status)
	}
}

func TestResourceStatusCPUSamples(t *testing.T) {
	g := &Gateway{}
	if g.ResourceStatus().CPUPercent != nil {
		t.Fatal("first sample has no previous CPU time")
	}
	g.resources.sampled = time.Now().Add(-time.Second)
	second := g.ResourceStatus()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if second.CPUPercent == nil || *second.CPUPercent < 0 {
			t.Fatal("expected a non-negative CPU measurement")
		}
	}
	if g.ResourceStatus().CPUPercent != second.CPUPercent {
		t.Fatal("CPU measurement was not shared")
	}
	g.resources.cpuTime = -1
	g.resources.sampled = time.Now().Add(-time.Second)
	if g.ResourceStatus().CPUPercent != nil {
		t.Fatal("a failed CPU reading must break the measurement interval")
	}
}

func TestResourceStatusGCCounters(t *testing.T) {
	g := &Gateway{}
	before := g.ResourceStatus()
	runtime.GC()
	g.resources.sampled = time.Time{}
	after := g.ResourceStatus()
	var reference runtime.MemStats
	runtime.ReadMemStats(&reference)
	if after.GCLiveMiB <= 0 || after.GCLiveMiB > after.RuntimeSysMiB || after.HeapReleasedMiB > after.RuntimeSysMiB ||
		after.GoRetainedMiB != after.RuntimeSysMiB-after.HeapReleasedMiB || after.HeapStacksMiB <= 0 ||
		after.HeapStacksMiB+after.LiveHeapMiB+after.HeapFreeMiB+after.HeapUnusedMiB > after.GoRetainedMiB {
		t.Fatalf("invalid heap breakdown: %+v", after)
	}
	if after.GCCycles <= before.GCCycles || after.GCCycles > reference.NumGC ||
		after.GCPauseMsTotal < before.GCPauseMsTotal || after.GCPauseMsTotal > float64(reference.PauseTotalNs)/float64(time.Millisecond) {
		t.Fatalf("inconsistent GC counters before=%+v after=%+v", before, after)
	}
}

func TestResourceStatusHeapAllocationRate(t *testing.T) {
	g := &Gateway{}
	if g.ResourceStatus().HeapAllocMiBPS != 0 {
		t.Fatal("first sample has no previous heap allocation counter")
	}
	data := make([]byte, 4<<20)
	g.resources.sampled = time.Now().Add(-time.Second)
	if status := g.ResourceStatus(); status.HeapAllocMiBPS < 2 {
		t.Fatalf("missing heap allocation rate after 4 MiB allocation: %+v", status)
	}
	runtime.KeepAlive(data)
}

func TestResourceStatusCache(t *testing.T) {
	g := &Gateway{}
	g.resources.status.Goroutines = -1
	g.resources.sampled = time.Now()
	if got := g.ResourceStatus(); got.Goroutines != -1 {
		t.Fatalf("fresh sample recomputed: %+v", got)
	}
	g.resources.sampled = time.Now().Add(-time.Second)
	if got := g.ResourceStatus(); got.Goroutines < 1 {
		t.Fatalf("expired sample reused: %+v", got)
	}
}

func BenchmarkResourceStatus(b *testing.B) {
	b.Run("refresh", func(b *testing.B) {
		g := &Gateway{}
		for b.Loop() {
			g.resources.sampled = time.Time{}
			g.ResourceStatus()
		}
	})
	b.Run("cached", func(b *testing.B) {
		g := &Gateway{}
		g.ResourceStatus()
		for b.Loop() {
			g.ResourceStatus()
		}
	})
}

func TestOwnerRows(t *testing.T) {
	for _, width := range []int{3, 6, 7, 14} {
		rows := make([]uint32, 1+width*3)
		rows[0] = 3
		rows[width], rows[width*2], rows[width*3] = 42, 7, 42
		if n, ok := countOwnerRows(rows, width, 42); !ok || n != 2 {
			t.Fatalf("%d words: %d %v", width, n, ok)
		}
		if _, ok := countOwnerRows(rows[:len(rows)-1], width, 42); ok {
			t.Fatal("truncated table accepted")
		}
		rows[0] = ^uint32(0)
		if _, ok := countOwnerRows(rows, width, 42); ok {
			t.Fatal("oversized row count accepted")
		}
	}
	if n, ok := countOwnerRows([]uint32{0}, 3, 42); !ok || n != 0 {
		t.Fatal("empty table was not measured")
	}
}
