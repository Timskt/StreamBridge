//go:build !unix && !windows && !lite && !liteweb

package editor

import (
	"errors"
	"os"
)

func lockBundleFile(*os.File) error {
	return errors.New("solution bundle locking is unavailable on this platform")
}
