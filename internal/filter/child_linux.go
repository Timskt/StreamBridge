//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

func childResources(pid int) (time.Duration, float64) {
	// Linux clock_getcpuclockid(pid) selects CPUCLOCK_SCHED across all
	// threads of the process. Avoid an architecture-dependent tick rate.
	var ts unix.Timespec
	clock := (^int32(pid) << 3) | 2
	cpu := time.Duration(-1)
	if unix.ClockGettime(clock, &ts) == nil {
		cpu = time.Duration(ts.Nano())
	}
	line, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
	if err != nil {
		return cpu, 0
	}
	fields := bytes.Fields(line)
	if len(fields) < 2 {
		return cpu, 0
	}
	pages, err := strconv.ParseUint(string(fields[1]), 10, 64)
	if err != nil {
		return cpu, 0
	}
	return cpu, float64(pages) * float64(os.Getpagesize()) / (1 << 20)
}
