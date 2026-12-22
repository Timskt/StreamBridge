package filter

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var getSystemTimes = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")

func CPUSupported() bool { return getSystemTimes.Find() == nil }

func readCPUTimes() cpuTimes {
	var idle, kernel, user windows.Filetime
	ok, _, _ := getSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if ok == 0 {
		return cpuTimes{}
	}
	// These are cumulative 100 ns intervals, not wall-clock timestamps.
	ticks := func(value windows.Filetime) uint64 {
		return uint64(value.HighDateTime)<<32 | uint64(value.LowDateTime)
	}
	// GetSystemTimes includes idle time in the kernel counter.
	return cpuTimes{total: ticks(kernel) + ticks(user), idle: ticks(idle)}
}
