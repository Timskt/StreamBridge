package filter

import (
	"testing"
	"time"
)

func TestCPUProcStat(t *testing.T) {
	for raw, expected := range map[string]cpuTimes{
		"cpu  100 20 10 50 5 1 2 3 15 20\ncpu0 1 2 3 4\n": {191, 55},
		"cpu 1 2 3 4\n":                    {10, 4},
		"cpu0 1 2 3 4\n":                   {},
		"cpu 1 2 3 4":                      {},
		"cpu 1 2 3\n":                      {},
		"cpu x 2 3 4\n":                    {},
		"cpu 18446744073709551615 1 0 0\n": {},
	} {
		if got := parseProcStat([]byte(raw)); got != expected {
			t.Errorf("parseProcStat(%q) = %+v, want %+v", raw, got, expected)
		}
	}
}

func TestCPUProcLive(t *testing.T) {
	before := readCPUTimes()
	if before.total == 0 {
		t.Skip("/proc/stat unavailable")
	}
	time.Sleep(time.Second)
	usage, ok := readCPUTimes().usageSince(before)
	if !CPUSupported() || !ok || usage < 0 || usage > 100 {
		t.Fatal("no valid CPU interval")
	}
	t.Logf("host CPU busy for %d%% of the sampled second", usage)
}

func BenchmarkCPURead(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if readCPUTimes().total == 0 {
			b.Skip("/proc/stat unavailable")
		}
	}
}
