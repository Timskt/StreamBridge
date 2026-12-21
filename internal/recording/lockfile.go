//go:build !lite && !liteweb

package recording

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func openLockFile(dir string) (*os.File, error) {
	path := filepath.Join(dir, ".streambridge-recording.lock")
	initial, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect recording lock: %w", err)
	}
	if err == nil && (initial.Mode()&os.ModeSymlink != 0 || !initial.Mode().IsRegular()) {
		return nil, errors.New("recording lock path must be a regular file")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open recording lock: %w", err)
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("inspect open recording lock: %w", err)
	}
	current, err := os.Lstat(path)
	if err != nil || current.Mode()&os.ModeSymlink != 0 || !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		file.Close()
		return nil, errors.New("recording lock path changed while opening")
	}
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return nil, fmt.Errorf("restrict recording lock: %w", err)
	}
	return file, nil
}
