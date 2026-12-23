package app

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"strings"
)

func readProcessResources(status *ResourceStatus) {
	status.RSSMiB = residentMemoryMiB()
	status.PrivateMiB = privateMemoryMiB()
	status.OpenFDs = openFDCount()
	status.OpenSockets = openSocketCount()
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

func openFDCount() int {
	const path = "/proc/self/fd"
	// Recent Linux kernels expose the open descriptor count as st_size.
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return int(info.Size())
	}
	dir, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer dir.Close()
	// On older kernels, bound the directory scan and omit incomplete counts.
	count := -1 // exclude the directory descriptor opened above
	for count < 16384 {
		names, err := dir.Readdirnames(128)
		count += len(names)
		if err == io.EOF {
			return max(0, count)
		}
		if err != nil {
			return 0
		}
	}
	return 0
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
	for _, line := range bytes.Split(data, []byte{'\n'}) {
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
	entries, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return 0
	}
	return len(entries)
}

func openSocketCount() int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if err == nil && strings.HasPrefix(target, "socket:[") {
			count++
		}
	}
	return count
}
