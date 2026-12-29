package app

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

func readProcessResources(status *ResourceStatus) time.Duration {
	status.RSSMiB, status.PrivateMiB, status.AnonymousRSSMiB = readMemoryRollup()
	if status.RSSMiB == 0 {
		status.RSSMiB = residentMemoryMiB()
	}
	status.OpenFDs, status.OpenSockets = descriptorCounts()
	status.Threads = threadCount()
	return readUnixUsage(status, 1024)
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
	_, remaining, ok := bytes.Cut(buf[:n], []byte(" "))
	if !ok {
		return 0
	}
	resident, _, _ := bytes.Cut(remaining, []byte(" "))
	pages, err := strconv.ParseUint(string(resident), 10, 64)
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

// readMemoryRollup samples the resident totals from a single kernel report.
// Anonymous residency is tracked separately because private residency also
// includes file-backed pages whose last other mapper may exit.
func readMemoryRollup() (rss, private, anonymous float64) {
	file, err := os.Open("/proc/self/smaps_rollup")
	if err != nil {
		return 0, 0, 0
	}
	defer file.Close()
	// A partial rollup would understate private memory. Reject oversized
	// reports instead of publishing a partial sample.
	var buf [4096]byte
	n := 0
	for {
		read, err := file.Read(buf[n:])
		n += read
		if err == io.EOF {
			break
		}
		if err != nil || read == 0 || n == len(buf) {
			return 0, 0, 0
		}
	}
	return parseMemoryRollup(buf[:n])
}

func parseMemoryRollup(data []byte) (rss, private, anonymous float64) {
	var rssKiB, privateKiB, anonKiB uint64
	for len(data) != 0 {
		line, rest, _ := bytes.Cut(data, []byte("\n"))
		data = rest
		name, field, _ := bytes.Cut(line, []byte(":"))
		key := string(name)
		switch key {
		case "Rss", "Private_Clean", "Private_Dirty", "Private_Hugetlb", "Anonymous":
		default:
			continue
		}
		digits, ok := bytes.CutSuffix(bytes.TrimSpace(field), []byte("kB"))
		if !ok {
			return 0, 0, 0
		}
		digits = bytes.TrimSpace(digits)
		value, err := strconv.ParseUint(string(digits), 10, 64)
		if err != nil {
			return 0, 0, 0
		}
		switch key {
		case "Rss":
			rssKiB = value
		case "Anonymous":
			anonKiB = value
		default:
			privateKiB += value
		}
	}
	return float64(rssKiB) / 1024, float64(privateKiB) / 1024, float64(anonKiB) / 1024
}

func threadCount() int {
	// procfs reports one link per task plus the two directory entries.
	var info unix.Stat_t
	if err := unix.Stat("/proc/self/task", &info); err != nil || info.Nlink < 3 {
		return 0
	}
	return int(info.Nlink - 2)
}
