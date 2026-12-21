//go:build windows && !lite && !liteweb

package recording

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

type directoryLock struct {
	file       *os.File
	overlapped windows.Overlapped
}

func acquireDirectoryLock(dir string) (*directoryLock, error) {
	file, err := openLockFile(dir)
	if err != nil {
		return nil, err
	}
	lock := &directoryLock{file: file}
	err = windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &lock.overlapped)
	if err != nil {
		_ = file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, errors.New("recording directory is already in use")
		}
		return nil, fmt.Errorf("lock recording directory: %w", err)
	}
	return lock, nil
}

func (l *directoryLock) Close() {
	if l == nil || l.file == nil {
		return
	}
	_ = windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &l.overlapped)
	_ = l.file.Close()
	l.file = nil
}
