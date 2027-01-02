//go:build !linux && !windows

package update

import "errors"

func openService(string) (managedService, error) {
	return nil, errors.New("--auto-rollback supports Linux systemd, Windows SCM services, and Windows scheduled tasks")
}
