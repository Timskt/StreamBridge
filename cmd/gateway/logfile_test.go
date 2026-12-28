package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunLogFileValidationBeforeWeb(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.log")
	for _, extra := range [][]string{
		{"--web", "--web-code-file", path + ".2"},
		{"--web", "--web-login-file", path + ".1"},
		{"--web", "--web-accounts-file", path + ".2"},
		{"--config", path + ".1"},
		{"--diagnostics-file", path},
		{"--log-files", "0"},
		{"--log-max-mib", "0"},
	} {
		args := []string{"run", "--config", filepath.Join(filepath.Dir(path), "missing.yaml"), "--log-file", path}
		err := run(append(args, extra...))
		if err == nil || !strings.Contains(err.Error(), "log") {
			t.Fatalf("expected log argument rejection before opening gateway files, got %v", err)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 0 {
		t.Fatal("a rejected run touched files", err)
	}
}
