package app

import (
	"sync"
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
	peakPagefileUsage  uintptr
}

// ProcessVmCounters (VM_COUNTERS_EX2) exposes resident private bytes on
// Windows 10, where GetProcessMemoryInfo may only return private commit.
// Only accept the full extended layout. Older kernels keep the PSAPI path.
type vmCountersEx2 struct {
	peakVirtual, virtual                          uintptr
	pageFaults                                    uint32
	peakWorkingSet, workingSet                    uintptr
	_                                             [4]uintptr // paged and nonpaged pool quotas
	pagefile, peakPagefile                        uintptr
	privateUsage, privateWorkingSet, sharedCommit uintptr
}

func readWindowsMemory(status *ResourceStatus) {
	const processVmCounters = 3
	var vm vmCountersEx2
	var returned uint32
	size := uint32(unsafe.Sizeof(vm))
	err := windows.NtQueryInformationProcess(windows.CurrentProcess(), processVmCounters, unsafe.Pointer(&vm), size, &returned)
	if err == nil && returned == size && vm.workingSet > 0 && vm.privateUsage > 0 {
		status.RSSMiB = float64(vm.workingSet) / bytesPerMiB
		status.PeakRSSMiB = float64(vm.peakWorkingSet) / bytesPerMiB
		status.PrivateMiB = float64(vm.privateUsage) / bytesPerMiB
		status.PeakPrivateMiB = float64(vm.peakPagefile) / bytesPerMiB
		if vm.privateWorkingSet <= vm.workingSet {
			status.PrivateRSSMiB = float64(vm.privateWorkingSet) / bytesPerMiB
		}
		return
	}
	process := uintptr(windows.CurrentProcess())
	if getProcessMemoryInfo.Find() == nil {
		var counters processMemoryCounters
		counters.size = uint32(unsafe.Sizeof(counters))
		ok, _, _ := getProcessMemoryInfo.Call(process, uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
		if ok != 0 {
			status.RSSMiB = float64(counters.workingSetSize) / bytesPerMiB
			status.PeakRSSMiB = float64(counters.peakWorkingSetSize) / bytesPerMiB
			status.PrivateMiB = float64(counters.pagefileUsage) / bytesPerMiB
			status.PeakPrivateMiB = float64(counters.peakPagefileUsage) / bytesPerMiB
		}
	}
}

func readProcessResources(status *ResourceStatus) time.Duration {
	sampleWindowsCounts(status)
	readWindowsMemory(status)
	process := uintptr(windows.CurrentProcess())
	if getProcessHandleCount.Find() == nil {
		var handles uint32
		ok, _, _ := getProcessHandleCount.Call(process, uintptr(unsafe.Pointer(&handles)))
		if ok != 0 {
			status.Handles = handles
		}
	}
	return windowsProcessCPUTime()
}

// Expensive operating system snapshots are shared across all status readers.
// Only counts for this process outlive a sample.
var windowsCounts struct {
	sync.Mutex
	sampled   time.Time
	threads   int
	endpoints *int
}

func sampleWindowsCounts(status *ResourceStatus) {
	windowsCounts.Lock()
	defer windowsCounts.Unlock()
	if time.Since(windowsCounts.sampled) >= 5*time.Second {
		pid := windows.GetCurrentProcessId()
		windowsCounts.threads = processThreads(pid)
		windowsCounts.endpoints = processEndpoints(pid)
		windowsCounts.sampled = time.Now()
	}
	status.Threads = windowsCounts.threads
	status.NetworkEndpoints = windowsCounts.endpoints
}

func processThreads(pid uint32) int {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == pid {
			return int(entry.Threads)
		}
	}
	return 0
}

var ipHelper = windows.NewLazySystemDLL("iphlpapi.dll")
var tcpEndpoints = ipHelper.NewProc("GetExtendedTcpTable")
var udpEndpoints = ipHelper.NewProc("GetExtendedUdpTable")

// TCP_TABLE_OWNER_PID_ALL and UDP_TABLE_OWNER_PID rows end with a DWORD PID.
// Rows include TCP listeners and UDP bindings. A row is not a socket handle.
func processEndpoints(pid uint32) *int {
	var buffer []uint32
	total := 0
	for _, table := range []struct {
		proc          *windows.LazyProc
		family, class uintptr
		words         int
	}{
		{tcpEndpoints, windows.AF_INET, 5, 6}, {tcpEndpoints, windows.AF_INET6, 5, 14},
		{udpEndpoints, windows.AF_INET, 1, 3}, {udpEndpoints, windows.AF_INET6, 1, 7},
	} {
		if table.proc.Find() != nil {
			return nil
		}
		for attempt := 0; ; attempt++ {
			size := uint32(len(buffer) * 4)
			result, _, _ := table.proc.Call(uintptr(unsafe.Pointer(unsafe.SliceData(buffer))), uintptr(unsafe.Pointer(&size)), 0, table.family, table.class, 0)
			if result == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) && attempt < 2 && size > 0 && size <= 1<<20 {
				buffer = make([]uint32, min(1<<18, (size+3)/4+128))
				continue
			}
			if result != 0 || size < 4 || size > uint32(len(buffer)*4) {
				return nil
			}
			count, ok := countOwnerRows(buffer[:size/4], table.words, pid)
			if !ok {
				return nil
			}
			total += count
			break
		}
	}
	return &total
}

func windowsProcessCPUTime() time.Duration {
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user) != nil {
		return -1
	}
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return time.Duration(ticks(kernel)+ticks(user)) * 100 * time.Nanosecond
}
