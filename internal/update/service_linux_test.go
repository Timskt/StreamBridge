package update

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func TestSystemdInspectsOnlyMatchingProcess(t *testing.T) {
	// The temporary shell process stands in for the main PID. Keep the
	// systemctl stub isolated so the host's service manager is never called.
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	diagnostics := write("health.json", "fixture")
	write("run", "printf ready\nread value\n")
	write("systemctl", `#!/bin/sh
if [ "$4" = show ] && [ "$6" = local.service ]; then
    printf 'ActiveState=active\nMainPID=%s\n' "$STREAMBRIDGE_TEST_SERVICE_PID"
elif [ "$5" = local.service ]; then
    echo "$4" >> "$STREAMBRIDGE_TEST_SERVICE_ACTIONS"
else
    exit 1
fi
`)
	t.Setenv("PATH", dir)
	process := exec.CommandContext(t.Context(), "/bin/sh", "run", "--diagnostics-file", diagnostics)
	process.Dir = dir
	in, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = process.Wait()
	})
	if _, err = io.ReadFull(out, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "actions")
	t.Setenv("STREAMBRIDGE_TEST_SERVICE_ACTIONS", log)
	t.Setenv("STREAMBRIDGE_TEST_SERVICE_PID", strconv.Itoa(process.Process.Pid))
	unit, err := openService("local")
	if err != nil {
		t.Fatal(err)
	}
	if err := unit.running(t.Context(), "/bin/sh", diagnostics); err != nil {
		t.Fatal(err)
	}
	if err := unit.running(t.Context(), diagnostics, diagnostics); err == nil {
		t.Fatal("wrong executable accepted")
	}
	if err := unit.running(t.Context(), "/bin/sh", log); err == nil {
		t.Fatal("wrong diagnostics accepted")
	}
	if err := unit.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := unit.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertFile(t, log, "stop\nstart\n")
}
