//go:build !lite || liteweb

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func lockCodeFile(f *os.File) error {
	// A buffered reader such as PowerShell Get-Content can read well past
	// EOF, including a second block at 4096. Keep the mandatory byte-range
	// lock at 4 GiB, outside reads of this small file. Close releases it.
	pos := windows.Overlapped{OffsetHigh: 1}
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &pos)
}
