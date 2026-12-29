//go:build linux || darwin

package app

import (
	"time"

	"golang.org/x/sys/unix"
)

func readUnixUsage(status *ResourceStatus, maxRSSDivisor float64) time.Duration {
	var usage unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &usage) != nil {
		return -1
	}
	// ru_maxrss is a high-water mark, in KiB on Linux and bytes on Darwin.
	status.PeakRSSMiB = float64(usage.Maxrss) / maxRSSDivisor
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
