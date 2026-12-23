//go:build linux

package gb28181

import (
	"bytes"
	"os"
	"strconv"
)

func playbackProcessCounters() (rssBytes uint64, handles uint64) {
	data, err := os.ReadFile("/proc/self/statm")
	if err == nil {
		fields := bytes.Fields(data)
		if len(fields) >= 2 {
			if pages, parseErr := strconv.ParseUint(string(fields[1]), 10, 64); parseErr == nil {
				rssBytes = pages * uint64(os.Getpagesize())
			}
		}
	}
	if entries, readErr := os.ReadDir("/proc/self/fd"); readErr == nil {
		handles = uint64(len(entries))
	}
	return rssBytes, handles
}
