//go:build !lite && !liteweb

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

func TestProgramCheckpointIsolatedFromRuleState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	path := filepath.Join(dir, "gateway.yaml")
	paths := config.AppearanceCheckpointPaths(path)
	key := strings.Repeat("a", 64)
	resume := virtualsource.Progress{ResumeNS: int64(500 * time.Millisecond)}
	write := func(name, value string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(name, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
	}
	open := func() (*appearanceCheckpointDisk, map[string]appearanceCheckpoint, map[string]virtualsource.Progress) {
		t.Helper()
		d, rules, programs := openAppearanceCheckpointDisk(path)
		if d == nil {
			t.Fatal("could not acquire private checkpoint lock")
		}
		return d, rules, programs
	}
	rules := fmt.Sprintf(`{"version":1,"entries":{"%s":{"elapsed_ns":200000000}}}`, key)
	programs := fmt.Sprintf(`{"version":1,"entries":{"%s":{"resume_ns":%d}}}`, key, resume.ResumeNS)
	write(paths[0], rules, 0600)
	write(paths[3], programs, 0600)
	first, restoredRules, restoredPrograms := open()
	if !first.appearanceOK || !first.programsOK || restoredRules[key].Elapsed != 200*time.Millisecond || restoredPrograms[key] != resume {
		t.Fatal("legacy rule and program sidecars were not read independently")
	}
	if second, _, _ := openAppearanceCheckpointDisk(path); second != nil {
		second.close()
		t.Fatal("a second gateway acquired the shared checkpoint lock")
	}
	first.close()

	for _, field := range []string{
		`"resume_ns":-1`,
		`"resume_ns":1,"advance_origin_ns":1`,
		fmt.Sprintf(`"advance_origin_ns":%d`, time.Now().Add(time.Hour).UnixNano()),
	} {
		write(paths[3], fmt.Sprintf(`{"version":1,"entries":{"%s":{%s}}}`, key, field), 0600)
		d, rules, programs := open()
		ok := d.appearanceOK && !d.programsOK && rules[key].Elapsed == 200*time.Millisecond && programs == nil
		d.close()
		if !ok {
			t.Fatalf("invalid program checkpoint %s affected rule restoration or was accepted", field)
		}
	}
	write(paths[0], `{"version":69,"entries":{}}`, 0600)
	write(paths[3], programs, 0600)
	write(paths[4], "private interrupted write", 0600)
	last, old, restored := open()
	defer last.close()
	if last.appearanceOK || !last.programsOK || old != nil || restored[key] != resume {
		t.Fatal("damaged rule sidecar blocked valid program restoration")
	}
	if _, err := os.Stat(paths[4]); !os.IsNotExist(err) {
		t.Fatal("private pending write was not cleaned up")
	}
}

func TestProgramCheckpointRejectsUnsafeStorage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.yaml")
	state := config.AppearanceCheckpointPaths(path)[3]
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	reject := func() {
		t.Helper()
		d, _, programs := openAppearanceCheckpointDisk(path)
		defer d.close()
		if d == nil || d.programsOK || !d.appearanceOK || programs != nil {
			t.Fatal("unsafe program path was used or disabled the rules sidecar")
		}
	}
	const valid = `{"version":1,"entries":{}}`
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(state, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(state, 0644); err != nil {
			t.Fatal(err)
		}
		reject()
		if err := os.Remove(state); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(dir, "separate-state")
	if err := os.WriteFile(other, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []func(string, string) error{os.Symlink, os.Link} {
		if err := alias(other, state); err == nil {
			reject()
			if err := os.Remove(state); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	if d, _, _ := openAppearanceCheckpointDisk(path); d != nil {
		d.close()
		t.Fatal("checkpoint state was allowed inside the asset catalog")
	}
}
