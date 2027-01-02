//go:build !lite && !liteweb && (unix || windows)

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandardCommandsRecoverBundleBeforeConfigLoad(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	journal := path + ".streambridge-bundle.json"
	args := []string{"run", "--config", path}
	if err := run(args); err == nil || strings.Contains(err.Error(), "solution bundle") {
		t.Fatalf("start with no journal should reach config load: %v", err)
	}
	if _, err := os.Stat(journal + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default startup created transaction state: %v", err)
	}
	if err := os.WriteFile(journal+".pending", []byte("interrupted before journal publication"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(args); err == nil || strings.Contains(err.Error(), "solution bundle") {
		t.Fatalf("run did not proceed to config load after recovery: %v", err)
	}
	if _, err := os.Stat(journal + ".pending"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run left unfinished journal state: %v", err)
	}
	if err := os.WriteFile(journal, []byte("malformed journal"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"run", "edit"} {
		if err := run([]string{command, "--config", path}); err == nil || !strings.Contains(err.Error(), "solution bundle recovery incomplete") {
			t.Fatalf("%s did not stop before loading an ambiguous transaction: %v", command, err)
		}
	}
	if err := run([]string{"validate", "--config", path}); err == nil || strings.Contains(err.Error(), "solution bundle") {
		t.Fatalf("read-only validation should only inspect the YAML: %v", err)
	}
	if got, err := os.ReadFile(journal); err != nil || string(got) != "malformed journal" {
		t.Fatalf("uncertain journal was edited by startup: %v", err)
	}
}
