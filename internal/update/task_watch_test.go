package update

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// The watch library must run under the dedicated -File host used by Task
// Scheduler. On Unix the same tests exercise its portable logic with pwsh.
func TestTaskWatch(t *testing.T) {
	shell := "pwsh"
	if runtime.GOOS == "windows" {
		shell = filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	} else if _, err := exec.LookPath(shell); err != nil {
		t.Skip("PowerShell is required for the Windows task watchdog regression")
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/favicon.ico" || r.URL.RawQuery != "" || r.URL.IsAbs() ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("expected anonymous local HEAD without cookies, query parameters or proxy")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		switch requests.Add(1) {
		case 2:
			w.Header().Del("Cross-Origin-Resource-Policy")
		case 3:
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(http.StatusFound)
			return
		case 4:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	untrusted := httptest.NewUnstartedServer(server.Config.Handler)
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	untrusted.StartTLS()
	defer untrusted.Close()
	watch, err := filepath.Abs(filepath.Join("..", "..", "deploy", "windows", "task-watch.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File",
		filepath.Join("testdata", "task-watch.ps1"))
	cmd.Env = append(os.Environ(), "SB_WATCH_LIBRARY="+watch, "SB_WATCH_DIR="+t.TempDir(), "SB_WATCH_CHILD="+self,
		"SB_WATCH_LISTENER="+strconv.Itoa(os.Getpid()), "SB_WATCH_HTTP="+server.URL, "SB_WATCH_TLS="+untrusted.URL)
	cmd.WaitDelay = time.Second
	if output, err := cmd.CombinedOutput(); err != nil || len(output) != 0 {
		t.Fatalf("watchdog regression: %v, %s", err, output)
	}
	if requests.Load() != 5 {
		t.Fatalf("expected five requests with no redirects or wrong-owner probes, got %d", requests.Load())
	}
}

func TestTaskWatchChild(t *testing.T) {
	value := os.Getenv("SB_WATCH_RESULT")
	if value == "" {
		t.Skip("only invoked as a supervised test process")
	}
	if value == "wait" {
		time.Sleep(15 * time.Second)
		t.Fatal("unresponsive worker was not stopped")
	}
	code, err := strconv.Atoi(value)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		os.Exit(code)
	}
}
