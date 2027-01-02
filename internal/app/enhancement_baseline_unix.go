//go:build unix && !lite && !liteweb

package app

import (
	"os"
	"syscall"
)

func openBaselineFile(root *os.Root, name string, flags int) (*os.File, error) {
	return root.OpenFile(name, flags|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0600)
}
