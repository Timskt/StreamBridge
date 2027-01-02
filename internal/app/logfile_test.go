package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestLogRingBoundsRestartAndLock(t *testing.T) {
	for _, count := range []int{1, 3} {
		dir := t.TempDir()
		path := filepath.Join(dir, "events.log")
		const limit = headerSize + 8
		open := func() *logRing {
			r, err := openLogRing(path, count, limit, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { r.Close() })
			return r
		}
		r := open()
		if duplicate, err := openLogRing(path, count, limit, io.Discard); err == nil {
			duplicate.Close()
			t.Fatal("duplicate instance acquired same slot")
		}
		for i := range 15 {
			if _, err := fmt.Fprintf(r, "%03d\n", i); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		r = open()
		if _, err := r.Write([]byte("015\n")); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Write([]byte("oversized\n")); !errors.Is(err, io.ErrShortWrite) {
			t.Fatal("large write accepted")
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != count {
			t.Fatalf("slot count %d %v", len(entries), err)
		}
		for i := range count {
			file := slotName(path, i)
			info, err := os.Stat(file)
			if err != nil || info.Size() != limit || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
				t.Fatal("slot size or permissions", err)
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			gen := 7 - (7-i)%count
			want := fmt.Sprintf("%s%020d\n%03d\n%03d\n", logMarker, gen, gen*2, gen*2+1)
			if string(data) != want {
				t.Fatalf("slot %d: got %q want %q", i, data, want)
			}
		}
	}
}

func TestLogFileProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.log")
	for _, reserved := range config.AppearanceCheckpointPaths(path) {
		opts := Options{LogFile: reserved, LogFiles: 1, LogMaxMiB: 4, ConfigFile: path}
		if opts.CheckLogPaths() == nil {
			t.Fatal("log file overlaps a checkpoint")
		}
	}
	for _, o := range []Options{
		{LogFile: "relative.log", LogFiles: 1, LogMaxMiB: 4},
		{LogFile: path, LogFiles: 17, LogMaxMiB: 4},
		{LogFile: path, LogFiles: 1, LogMaxMiB: -1},
		{LogFile: path, LogFiles: 3, LogMaxMiB: 4, ConfigFile: path},
		{LogFile: path + ".streambridge-variables.json", LogFiles: 1, LogMaxMiB: 4, ConfigFile: path},
		{LogFile: path + ".streambridge-variables.json.lock", LogFiles: 1, LogMaxMiB: 4, ConfigFile: path},
		{LogFile: path + ".streambridge-variables.json.pending", LogFiles: 1, LogMaxMiB: 4, ConfigFile: path},
		{LogFile: path, LogFiles: 3, LogMaxMiB: 4, WatchPath: path + ".1"},
		{LogFile: path, LogFiles: 3, LogMaxMiB: 4, WebCodeFile: path + ".2"},
		{LogFile: path, LogFiles: 3, LogMaxMiB: 4, WebReadOnlyCodeFile: path + ".2"},
		{LogFile: path, LogFiles: 3, LogMaxMiB: 4, WebAccountsFile: path + ".1"},
		{LogFile: path, LogFiles: 3, LogMaxMiB: 4, DiagnosticsFile: path + ".1"},
	} {
		if err := o.CheckLogPaths(); err == nil {
			t.Fatal("unsafe log paths or limits accepted")
		}
	}
	if err := os.Symlink(dir, filepath.Join(dir, "alias")); err == nil {
		o := Options{LogFile: path, LogFiles: 3, LogMaxMiB: 4, DiagnosticsFile: filepath.Join(dir, "alias", "events.log.1")}
		if o.CheckLogPaths() == nil {
			t.Fatal("directory alias collision")
		}
	}
	other := filepath.Join(dir, "other")
	data := []byte(strings.Repeat("unrelated", 20))
	if err := os.WriteFile(other, data, 0600); err != nil {
		t.Fatal(err)
	}
	reject := func(path string) {
		if r, err := openLogRing(path, 1, 1024, io.Discard); err == nil {
			r.Close()
			t.Fatal("unrelated file was accepted")
		}
	}
	reject(other)
	if err := os.Symlink(other, path); err == nil {
		reject(path)
	}
	if got, err := os.ReadFile(other); err != nil || !bytes.Equal(got, data) {
		t.Fatal("unrelated file modified")
	}
	existing := filepath.Join(dir, "previous.log")
	if err := os.WriteFile(existing, []byte(fmt.Sprintf("%s%020d\n", logMarker, 0)), 0600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(existing, 0644); err != nil {
			t.Fatal(err)
		}
		reject(existing)
		if err := os.Chmod(existing, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(existing, existing+".alias"); err == nil {
		reject(existing)
	}
}

func TestLogFileSafeEventsAndConcurrency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.log")
	level := new(slog.LevelVar)
	o := Options{LogFile: path, LogMaxMiB: 1, LogFiles: 1}
	logger, closeLog, err := o.openLogger(level, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	logger.With("secret", "PRIVATE").WithGroup("PRIVATE").Warn("gateway alert", "source", "alpha", "reason", "input_stalled", "data", "PRIVATE", "error", errors.New("PRIVATE"))
	logger.Warn("PRIVATE", "token", "PRIVATE")
	logger.Info("GB28181 INVITE accepted", "tcp", true, "call_id", "PRIVATE", "target", "rtsp://PRIVATE", "password", "PRIVATE")
	level.Set(slog.LevelWarn)
	logger.Info("starting gateway")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				logger.Warn("RTP send failed", "error", "PRIVATE")
			}
		})
	}
	wg.Wait()
	closeLog()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "PRIVATE") || strings.Contains(text, "starting gateway") || !strings.Contains(text, "source=alpha reason=input_stalled") || !strings.Contains(text, "tcp=true") || strings.Count(text, "RTP send failed") != 80 {
		t.Fatal("event redaction, level or concurrent write failure")
	}
}

func TestLogFileRuntime(t *testing.T) {
	cfg, err := config.Parse([]byte(fmt.Sprintf(`rtsp_listen: "127.0.0.1:%d"
sources:
  - id: camera
    url: rtsp://127.0.0.1:1/input
    on_demand: true
    rtsp_outputs:
      - path: live
        username: test
        password: placeholder
`, freePort(t))))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "events.log")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	o := Options{LogFile: path, LogMaxMiB: 1, LogFiles: 1, Serve: func(context.Context, *Gateway) error { return nil }}
	if err := RunWithOptions(ctx, cfg, "test", o); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("starting gateway")) {
		t.Fatal("missing runtime startup event", err)
	}
	r, err := openLogRing(path, 1, 1<<20, io.Discard)
	if err != nil {
		t.Fatal("runtime kept log locked", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}
