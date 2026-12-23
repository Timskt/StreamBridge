//go:build windows

package gb28181

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var playbackKernel32 = windows.NewLazySystemDLL("kernel32.dll")
var playbackGetProcessMemoryInfo = playbackKernel32.NewProc("K32GetProcessMemoryInfo")
var playbackGetProcessHandleCount = playbackKernel32.NewProc("GetProcessHandleCount")

type playbackProcessMemoryCounters struct {
	size               uint32
	pageFaultCount     uint32
	peakWorkingSetSize uintptr
	workingSetSize     uintptr
	_                  [6]uintptr
}

func playbackProcessCounters() (rssBytes uint64, handles uint64) {
	process := uintptr(windows.CurrentProcess())
	if playbackGetProcessMemoryInfo.Find() == nil {
		var counters playbackProcessMemoryCounters
		counters.size = uint32(unsafe.Sizeof(counters))
		ok, _, _ := playbackGetProcessMemoryInfo.Call(process, uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
		if ok != 0 {
			rssBytes = uint64(counters.workingSetSize)
		}
	}
	if playbackGetProcessHandleCount.Find() == nil {
		var count uint32
		ok, _, _ := playbackGetProcessHandleCount.Call(process, uintptr(unsafe.Pointer(&count)))
		if ok != 0 {
			handles = uint64(count)
		}
	}
	return rssBytes, handles
}
