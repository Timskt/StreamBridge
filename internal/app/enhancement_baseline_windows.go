//go:build !lite && !liteweb

package app

import "os"

func openBaselineFile(root *os.Root, name string, flags int) (*os.File, error) {
	return root.OpenFile(name, flags, 0600)
}
