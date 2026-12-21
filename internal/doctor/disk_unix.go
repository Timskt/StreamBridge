//go:build !windows

package doctor

import "golang.org/x/sys/unix"

func diskAvailable(path string) (uint64, bool) {
	var s unix.Statfs_t
	if err := unix.Statfs(path, &s); err != nil {
		return 0, false
	}
	return uint64(s.Bavail) * uint64(s.Bsize) / (1024 * 1024), true
}
