package update

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/status"
)

type fixtureService struct {
	exe, path, failure string
	starts, stops      int
	controllerClosed   bool
	cancel             context.CancelFunc
}

func (s *fixtureService) running(_ context.Context, exe, path string) error {
	if exe != s.exe || path != s.path || s.failure == "inactive" || s.failure == "crash" && s.starts == 1 {
		return errors.New("not active")
	}
	return nil
}

func (s *fixtureService) close() { s.controllerClosed = true }

func (s *fixtureService) stop(context.Context) error {
	s.stops++
	if s.failure == "stop" {
		return errors.New("failed to stop service")
	}
	return nil
}

func (s *fixtureService) start(context.Context) error {
	s.starts++
	if _, err := os.Stat(s.exe + ".update"); err != nil {
		return errors.New("update lock released prematurely")
	}
	if s.failure == "both" || s.failure == "start" && s.starts == 1 {
		return errors.New("start failed")
	}
	if s.starts == 1 {
		switch s.failure {
		case "interrupted":
			s.cancel()
			return context.Canceled
		case "stale":
			return nil
		case "backup":
			if err := os.WriteFile(s.exe+".previous", []byte("externally changed"), 0700); err != nil {
				return err
			}
			return errors.New("service failed after another installer changed the backup")
		}
	}
	// Simulate six seconds of live diagnostics on the virtual test clock.
	time.Sleep(6 * time.Second)
	return s.writeHealth()
}

func (s *fixtureService) writeHealth() error {
	monitor := status.NewMonitor(time.Now().Add(-6*time.Second), 5, nil)
	for _, sample := range serviceSamples(time.Now()) {
		if s.starts == 1 {
			switch s.failure {
			case "registration":
				sample.Sources[0].Targets[0].State = "retrying"
			case "stalled":
				sample.Sources[0].VideoFrames = 1
			case "alert":
				sample.Sources[0].LastFrameSeconds = 20
			}
		}
		monitor.Record(sample.Time, sample.Snapshot)
	}
	return monitor.WriteHistory(s.path)
}

func TestCanonicalWindowsPathSeparatorsAndDevicePrefixes(t *testing.T) {
	cases := []struct {
		left, right string
		want        bool
	}{
		{`D:\bird\StreamBridge\streambridge.exe`, `d:/bird/StreamBridge/streambridge.exe`, true},
		{`\\?\D:\bird\streambridge.exe`, `D:/bird/streambridge.exe`, true},
		{`\\?\UNC\fileserver\gateway\streambridge.exe`, `\\fileserver\gateway\streambridge.exe`, true},
		{`D:\bird\streambridge.exe`, `D:\bird\other.exe`, false},
	}
	for _, tc := range cases {
		left := canonicalWindowsPath(tc.left)
		right := canonicalWindowsPath(tc.right)
		if got := strings.EqualFold(left, right); got != tc.want {
			t.Errorf("canonicalWindowsPath(%q)=%q, %q=%q, equal=%v want %v",
				tc.left, left, tc.right, right, got, tc.want)
		}
	}
}

func TestWindowsSamePathAcceptsNativeAndSlashServicePaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows filesystem path resolution")
	}
	file := filepath.Join(t.TempDir(), "streambridge.exe")
	if err := os.WriteFile(file, []byte("test executable"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Clean(file), strings.ReplaceAll(file, `\`, "/"), `\\?\` + file} {
		if !samePath(file, path) {
			t.Errorf("samePath(%q, %q) rejected the same Windows file", file, path)
		}
	}
}

func TestAutomaticRollbackServiceLifecycle(t *testing.T) {
	for _, tc := range []struct {
		failure, want, installed, backup string
		stops, starts                    int
	}{
		{"", "", "new", "old", 1, 1},
		{"inactive", "not active", "old", "prior", 0, 0},
		{"stop", "stop before install", "old", "prior", 1, 1},
		{"start", "restored previous executable", "old", "new", 2, 2},
		{"interrupted", "restored previous executable", "old", "new", 2, 2},
		{"stale", "restored previous executable", "old", "new", 2, 2},
		{"crash", "not active", "old", "new", 2, 2},
		{"registration", "registration incomplete", "old", "new", 2, 2},
		{"stalled", "frame count stalled", "old", "new", 2, 2},
		{"alert", "service unhealthy", "old", "new", 2, 2},
		{"both", "previous executable restored but service did not recover", "old", "new", 2, 2},
		{"backup", "previous executable changed", "new", "externally changed", 1, 1},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				exe := filepath.Join(dir, "streambridge")
				candidate := filepath.Join(exe+".update", "new.exe")
				if err := os.Mkdir(exe+".update", 0700); err != nil {
					t.Fatal(err)
				}
				for path, content := range map[string]string{exe: "old", candidate: "new", exe + ".previous": "prior"} {
					if err := os.WriteFile(path, []byte(content), 0700); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				s := &fixtureService{exe: exe, path: filepath.Join(dir, "health.json"), failure: tc.failure, cancel: cancel}
				if err := s.writeHealth(); err != nil {
					t.Fatal(err)
				}
				g := ServiceCheck{service: s, exe: exe, DiagnosticsFile: s.path, Window: 5 * time.Second, Timeout: 20 * time.Second}
				before, err := digest(exe)
				if err != nil {
					t.Fatal(err)
				}
				after, err := digest(candidate)
				if err != nil {
					t.Fatal(err)
				}
				err = g.install(ctx, exe, candidate, before, after)
				if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("expected %s, got %v", tc.want, err)
				}
				if s.starts != tc.starts || s.stops != tc.stops {
					t.Fatalf("starts=%d stops=%d", s.starts, s.stops)
				}
				assertFile(t, exe, tc.installed)
				assertFile(t, exe+".previous", tc.backup)
			})
		})
	}
}

func TestSupervisedReleaseUsesExistingUpdateTransaction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test release is a shell script")
	}
	const name = "streambridge-linux-amd64.tar.gz"
	const next = "#!/bin/sh\necho v1.0.0\n"
	pkg := archiveFixture(t, false, next, "streambridge-linux-amd64/streambridge")
	api := mockAPI{"latest": `{"tag_name":"v1.0.0","assets":[{"id":1,"name":"SHA256SUMS"},{"id":2,"name":"streambridge-linux-amd64.tar.gz"}]}`,
		"assets/1": fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name), "assets/2": pkg}
	for _, current := range []string{"old", next} {
		dir := t.TempDir()
		exe := filepath.Join(dir, "gateway")
		for path, content := range map[string]string{exe: current, exe + ".previous": "saved"} {
			if err := os.WriteFile(path, []byte(content), 0700); err != nil {
				t.Fatal(err)
			}
		}
		s := &fixtureService{exe: exe, path: filepath.Join(dir, "health.json"), failure: "both"}
		if err := s.writeHealth(); err != nil {
			t.Fatal(err)
		}
		g := ServiceCheck{Name: "streambridge", service: s, DiagnosticsFile: s.path, Window: 5 * time.Second, Timeout: 25 * time.Second}
		_, err := installRelease(t.Context(), exe, &http.Client{Transport: api}, "latest", name, "", Options{Service: &g})
		if current == next {
			if err != nil || s.starts != 0 || s.stops != 0 {
				t.Fatal("identical release restarted the service", err)
			}
			assertFile(t, exe+".previous", "saved")
		} else {
			if err == nil || !strings.Contains(err.Error(), "previous executable restored") {
				t.Fatal("failed update did not restore old executable", err)
			}
			assertFile(t, exe+".previous", next)
		}
		assertFile(t, exe, current)
		if _, err := os.Stat(exe + ".update"); !os.IsNotExist(err) || !s.controllerClosed {
			t.Fatal("retained service handle or update lock")
		}
	}
}
