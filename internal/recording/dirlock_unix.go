//go:build unix && !lite && !liteweb

package recording

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

type directoryLock struct {
	file *os.File
}

func acquireDirectoryLock(dir string) (*directoryLock, error) {
	file, err := openLockFile(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errors.New("recording directory is already in use")
		}
		return nil, fmt.Errorf("lock recording directory: %w", err)
	}
	return &directoryLock{file: file}, nil
}

func (l *directoryLock) Close() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
