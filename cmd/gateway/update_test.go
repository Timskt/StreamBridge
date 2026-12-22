package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateRequiresExplicitServiceOptIn(t *testing.T) {
	for _, flags := range [][]string{{"--service", "local"}, {"--health-window", "5s"}, {"--health-timeout", "60s"},
		{"--diagnostics-file", "file"}, {"--auto-rollback=false", "--require-video"}} {
		if err := run(append([]string{"update"}, flags...)); err == nil || !strings.Contains(err.Error(), "requires --auto-rollback") {
			t.Fatalf("accepted unguarded flags %q: %v", flags, err)
		}
	}
	path := filepath.Join(t.TempDir(), "health.json")
	for _, flags := range [][]string{{}, {"--service", "local", "--diagnostics-file", "relative"},
		{"--service", "-invalid", "--diagnostics-file", path},
		{"--service", "local", "--diagnostics-file", path, "--health-window", "2s"},
		{"--service", "local", "--diagnostics-file", path, "--health-timeout", "5s"}} {
		if err := run(append([]string{"update", "--auto-rollback"}, flags...)); err == nil || !strings.Contains(err.Error(), "--") {
			t.Fatalf("accepted invalid service flags %q: %v", flags, err)
		}
	}
}
