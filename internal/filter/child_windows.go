//go:build !lite && !liteweb

package filter

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var childMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

func childResources(pid int) (time.Duration, float64) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return -1, 0
	}
	defer windows.CloseHandle(handle)
	var created, exited, kernel, user windows.Filetime
	cpu := time.Duration(-1)
	if windows.GetProcessTimes(handle, &created, &exited, &kernel, &user) == nil {
		ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
		cpu = time.Duration(ticks(kernel)+ticks(user)) * 100 * time.Nanosecond
	}
	// PROCESS_MEMORY_COUNTERS from psapi.h. SIZE_T is pointer-sized.
	var counters struct {
		size, pageFaults uint32
		peak, workingSet uintptr
		_                [6]uintptr
	}
	if childMemoryInfo.Find() == nil {
		counters.size = uint32(unsafe.Sizeof(counters))
		ok, _, _ := childMemoryInfo.Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
		if ok != 0 {
			return cpu, float64(counters.workingSet) / (1 << 20)
		}
	}
	return cpu, 0
}
