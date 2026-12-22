//go:build windows

package doctor

import "golang.org/x/sys/windows"

func diskAvailable(path string) (uint64, bool) {
	directory, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var free uint64
	if err := windows.GetDiskFreeSpaceEx(directory, &free, nil, nil); err != nil {
		return 0, false
	}
	return free / (1024 * 1024), true
}
