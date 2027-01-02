package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"streambridge/internal/config"
)

// Protect sidecars before login, diagnostics or TLS setup can use a path
// which is absent today but will be atomically replaced after a variable write.
func checkVariableStoragePaths(configPath string, paths ...string) error {
	variables := config.VariableSnapshotPaths(configPath)
	checkpoints := config.AppearanceCheckpointPaths(configPath)
	sidecars := append(variables[:], checkpoints[:]...)
	for _, path := range paths {
		if path == "" {
			continue
		}
		file, _ := os.Stat(path)
		parent, _ := os.Stat(filepath.Dir(path))
		for _, reserved := range sidecars {
			other, _ := os.Stat(reserved)
			dir, _ := os.Stat(filepath.Dir(reserved))
			if os.SameFile(file, other) || os.SameFile(parent, dir) && strings.EqualFold(filepath.Base(path), filepath.Base(reserved)) {
				return errors.New("gateway state requires separate paths from diagnostics, web credentials and TLS files")
			}
		}
	}
	return nil
}
