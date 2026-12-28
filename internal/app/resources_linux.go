package app

import (
	"bytes"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func readProcessResources(status *ResourceStatus) {
	status.RSSMiB = residentMemoryMiB()
	status.PrivateMiB = privateMemoryMiB()
	status.OpenFDs, status.OpenSockets = descriptorCounts()
	status.Threads = threadCount()
}

func residentMemoryMiB() float64 {
	file, err := os.Open("/proc/self/statm")
	if err != nil {
		return 0
	}
	defer file.Close()
	// The first two columns are virtual and resident pages, respectively.
	var buf [128]byte
	n, err := file.Read(buf[:])
	if err != nil {
		return 0
	}
	fields := bytes.Fields(buf[:n])
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseUint(string(fields[1]), 10, 64)
	if err != nil {
		return 0
	}
	return float64(pages) * float64(os.Getpagesize()) / bytesPerMiB
}

// Limit both memory and syscalls on a busy gateway. A partial socket count
// would look like a real drop, so omit it when the scan cannot finish.
func descriptorCounts() (fds, sockets int) {
	const limit = 16384
	dir, err := os.Open("/proc/self/fd")
	if err != nil {
		return 0, 0
	}
	defer dir.Close()
	fd := int(dir.Fd())
	// Linux 6.2+ reports the count in st_size, including this directory.
	var info unix.Stat_t
	if unix.Fstat(fd, &info) == nil && info.Size > 0 {
		fds = int(info.Size - 1)
		if fds > limit {
			return fds, 0
		}
	}
	var prefix [len("socket:[")]byte
	count := -1
	for {
		names, err := dir.Readdirnames(128)
		count += len(names)
		if count > limit || err != nil && err != io.EOF {
			return fds, 0
		}
		for _, name := range names {
			n, err := unix.Readlinkat(fd, name, prefix[:])
			if err == nil && n == len(prefix) && string(prefix[:]) == "socket:[" {
				sockets++
			}
		}
		if err == io.EOF {
			return max(0, count), sockets
		}
	}
}

// privateMemoryMiB reads the kernel's aggregate smaps view. It is a best-effort
// diagnostic value and may be unavailable in restricted containers. Unlike RSS
// it excludes shared pages, so the two values must not be added together.
func privateMemoryMiB() float64 {
	data, err := os.ReadFile("/proc/self/smaps_rollup")
	if err != nil {
		return 0
	}
	var kib uint64
	for line := range bytes.Lines(data) {
		if !bytes.HasPrefix(line, []byte("Private_")) {
			continue
		}
		fields := bytes.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseUint(string(fields[1]), 10, 64)
		if err == nil {
			kib += value
		}
	}
	return float64(kib) / 1024
}

func threadCount() int {
	// procfs reports one link per task plus the two directory entries.
	var info unix.Stat_t
	if err := unix.Stat("/proc/self/task", &info); err != nil || info.Nlink < 3 {
		return 0
	}
	return int(info.Nlink - 2)
}
