//go:build unix && (!lite || liteweb)

package main

import (
	"os"
	"syscall"
)

func lockCodeFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
