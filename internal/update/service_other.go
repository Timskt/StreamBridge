//go:build !linux && !windows

package update

import "errors"

func openService(string) (managedService, error) {
	return nil, errors.New("--auto-rollback supports Linux systemd and Windows SCM services")
}
