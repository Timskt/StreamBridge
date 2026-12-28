package app

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	getProcessMemoryInfo  = kernel32.NewProc("K32GetProcessMemoryInfo")
	getProcessHandleCount = kernel32.NewProc("GetProcessHandleCount")
)

// PROCESS_MEMORY_COUNTERS from psapi.h. SIZE_T follows the pointer width.
type processMemoryCounters struct {
	size               uint32
	pageFaultCount     uint32
	peakWorkingSetSize uintptr
	workingSetSize     uintptr
	_                  [4]uintptr // pool quotas
	pagefileUsage      uintptr
	_                  uintptr // peak pagefile usage
}

func readProcessResources(status *ResourceStatus) {
	process := uintptr(windows.CurrentProcess())
	if getProcessMemoryInfo.Find() == nil {
		var counters processMemoryCounters
		counters.size = uint32(unsafe.Sizeof(counters))
		ok, _, _ := getProcessMemoryInfo.Call(process, uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
		if ok != 0 {
			status.RSSMiB = float64(counters.workingSetSize) / bytesPerMiB
			status.PrivateMiB = float64(counters.pagefileUsage) / bytesPerMiB
		}
	}
	if getProcessHandleCount.Find() == nil {
		var handles uint32
		ok, _, _ := getProcessHandleCount.Call(process, uintptr(unsafe.Pointer(&handles)))
		if ok != 0 {
			status.Handles = handles
		}
	}
}

func processCPUTime() time.Duration {
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user) != nil {
		return -1
	}
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return time.Duration(ticks(kernel)+ticks(user)) * 100 * time.Nanosecond
}
