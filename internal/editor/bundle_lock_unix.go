//go:build unix && !lite && !liteweb

package editor

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockBundleFile(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
