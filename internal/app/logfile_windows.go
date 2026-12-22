package app

import (
	"os"

	"golang.org/x/sys/windows"
)

func privateAndLocked(file *os.File, _ os.FileInfo) bool {
	h := windows.Handle(file.Fd())
	var info windows.ByHandleFileInformation
	// Keep the mandatory lock beyond the maximum log size so tailing works.
	pos := windows.Overlapped{OffsetHigh: 1}
	return windows.GetFileInformationByHandle(h, &info) == nil && info.NumberOfLinks == 1 &&
		windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &pos) == nil
}
