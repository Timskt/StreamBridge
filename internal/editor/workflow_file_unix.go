//go:build unix && !lite && !liteweb

package editor

import (
	"os"
	"syscall"
)

func openWorkflowSetFile(root *os.Root, name string) (*os.File, error) {
	// A FIFO substituted after Lstat must not stall the watcher or HTTP.
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func privateWorkflowSetEntry(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (info.IsDir() || stat.Nlink == 1)
}

func privateWorkflowSetFile(_ *os.File, info os.FileInfo) bool { return privateWorkflowSetEntry(info) }

func adapterOwnedByService(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func adapterLocalVolume(string) bool { return true }
