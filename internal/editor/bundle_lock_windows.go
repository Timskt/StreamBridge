//go:build windows && !lite && !liteweb

package editor

import (
	"os"

	"golang.org/x/sys/windows"
)

func lockBundleFile(file *os.File) error {
	var offset windows.Overlapped
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset)
}
