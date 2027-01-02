package main

import (
	"os"
	"path/filepath"
	"testing"

	"streambridge/internal/config"
)

func TestVariableStorageRejectsOverlappingPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.yaml")
	for _, reserved := range config.VariableSnapshotPaths(path) {
		if checkVariableStoragePaths(path, reserved) == nil {
			t.Fatal("new file overlaps a prospective variable sidecar")
		}
	}
	for _, reserved := range config.AppearanceCheckpointPaths(path) {
		if checkVariableStoragePaths(path, reserved) == nil {
			t.Fatal("private credential or diagnostic path overlaps a checkpoint")
		}
	}
	other := filepath.Join(dir, "isolated.txt")
	if err := checkVariableStoragePaths(path, other); err != nil {
		t.Fatal(err)
	}
	snapshot := path + config.VariableSnapshotSuffix
	if err := os.WriteFile(snapshot, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(snapshot, other); err != nil {
		t.Skip(err)
	}
	if checkVariableStoragePaths(path, other) == nil {
		t.Fatal("an alias to the variable snapshot was accepted")
	}
}
