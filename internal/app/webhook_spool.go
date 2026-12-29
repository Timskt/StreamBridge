package app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// A single gateway owns all receiver slots until its workers have stopped.
func openWebhookSpool(path string) (*os.Root, *os.File, error) {
	invalid := errors.New("--webhook-spool requires a dedicated private absolute directory")
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, nil, invalid
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, nil, invalid
	}
	const name = "streambridge-webhook.lock"
	if prior, err := root.Lstat(name); err == nil && !prior.Mode().IsRegular() {
		root.Close()
		return nil, nil, invalid
	}
	lock, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		root.Close()
		return nil, nil, invalid
	}
	info, err = lock.Stat()
	if err != nil || !info.Mode().IsRegular() || !privateAndLocked(lock, info) {
		lock.Close()
		root.Close()
		return nil, nil, errors.New("webhook spool is unavailable or already in use")
	}
	return root, lock, nil
}
