//go:build !linux && !windows

package filter

func CPUSupported() bool { return false }

func readCPUTimes() cpuTimes { return cpuTimes{} }
