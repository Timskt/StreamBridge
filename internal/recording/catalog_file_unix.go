//go:build unix && !lite && !liteweb

package recording

import (
	"os"
	"syscall"
)

func privateRecordingInfo(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}

func openRecordingFile(root *os.Root, name string) (*os.File, error) {
	// A FIFO substituted between Lstat and OpenFile must not block the reader.
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func privateRecordingHandle(_ *os.File, info os.FileInfo) bool {
	return privateRecordingInfo(info)
}

func privateRecordingEntry(_ *os.Root, _ string, _ os.FileInfo) bool { return true }
