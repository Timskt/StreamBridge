//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestAssetReplacementBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_ASSET_REPLACE_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_ASSET_REPLACE_BROWSER=1 to run the real-browser integration")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("Node.js is required for the opt-in browser integration")
	}
	f := newLiveAssetFixture(t)
	const oldFile, newFile = "before.mp4", "after.mp4"
	viewer := rand.Text()
	web := f.api.server
	accounts, err := json.Marshal([]monitorAccount{{ID: "preview", Role: "viewer", Code: viewer, Streams: []string{"camera/main"}}})
	if err != nil || web.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("configure scoped loopback viewer")
	}
	// A separate high-contrast tail certifies that a quick replacement has not
	// cut the old activation short. The upper colour band identifies the clip
	// while the moving pattern underneath distinguishes successive frames.
	oldPattern := assetLivePattern("red", 12) + ",drawbox=x=0:y=0:w=iw:h=90:color=orange:t=fill:enable='between(t,7,9)',drawbox=x=0:y=0:w=iw:h=90:color=magenta:t=fill:enable='gte(t,9)'"
	encodeBrowserAsset(t, filepath.Join(f.dir, oldFile), oldPattern)
	candidate := filepath.Join(t.TempDir(), newFile)
	encodeBrowserAsset(t, candidate, assetLivePattern("blue", 3))
	f.addRoute(config.Filter{ID: "main",
		DirectorScenes: []config.DirectorScene{{ID: "insert", Name: "换版测试", Audio: "camera", Layers: []config.FilterLayer{
			{Type: "video", FullFrame: true, File: oldFile, Appearance: &config.AppearanceRule{ID: "clip", Mode: "manual", Playback: "once"}},
			{Type: "mask", X: 8, Y: 8, Width: 48, Height: 48},
		}}},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, f.config)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("local gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("local gateway did not release workers within 6 seconds")
		}
	}()
	processCtx, cancelProcess := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancelProcess()
	command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "asset-replace-live-smoke.cjs"))
	command.Env = append(browserProcessEnv(),
		"STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code, "STREAMBRIDGE_VIEWER_CODE="+viewer,
		"STREAMBRIDGE_TEST_CANDIDATE="+candidate, "STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")),
	)
	output, err := command.CombinedOutput()
	message := strings.NewReplacer(web.code, "[redacted]", viewer, "[redacted]").Replace(string(output))
	if err != nil {
		t.Fatalf("real-browser asset replacement: %v\n%s", err, message)
	}
	t.Log(strings.TrimSpace(message))
	if plays := f.camera.plays.Load(); plays != 1 {
		t.Fatalf("asset replacement caused %d camera PLAY requests, want one", plays)
	}
	if err := f.camera.waitForNoSessions(14 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "encoder remained active after the last preview closed", 5*time.Second, func() bool {
		for _, branch := range gateway.ProcessingStatus() {
			if branch.PID != 0 || branch.State != "idle" {
				return false
			}
		}
		return true
	})
	if entries, err := filepath.Glob(filepath.Join(f.scratch, "streambridge-filter-*")); err != nil || len(entries) != 0 {
		t.Fatalf("private encoder staging remains: %d directories, %v", len(entries), err)
	}
	t.Log("camera PLAY requests: 1, remaining RTSP sessions, encoder workers and staged clips: 0")
}

func startAssetBrowserGateway(t *testing.T, ctx context.Context, web *Server, local config.Config) (*app.Gateway, <-chan error) {
	t.Helper()
	// The configured RTSP listener requires an explicit nonzero port. Retry
	// only when another process wins the race to bind the freshly chosen port.
	const wsaAddressInUse = syscall.Errno(10048)
	ready, done := make(chan *app.Gateway, 1), make(chan error, 1)
	for range 4 {
		local.RTSPListen = fmt.Sprintf("127.0.0.1:%d", loopbackPort(t))
		raw := historyYAML(t, local)
		if err := os.WriteFile(web.path, raw, 0600); err != nil {
			t.Fatal("write local asset replacement configuration")
		}
		cfg, err := config.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			done <- app.RunWithOptions(ctx, cfg, "asset-replace-browser-test", app.Options{ConfigFile: web.path, Serve: func(ctx context.Context, gateway *app.Gateway) error {
				ready <- gateway
				return web.Run(ctx, gateway)
			}})
		}()
		select {
		case gateway := <-ready:
			return gateway, done
		case err := <-done:
			if !errors.Is(err, syscall.EADDRINUSE) && !errors.Is(err, wsaAddressInUse) {
				t.Fatalf("start local gateway: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("local gateway did not start within 6 seconds")
		}
	}
	t.Fatal("could not allocate a free loopback RTSP port")
	return nil, nil
}

func encodeBrowserAsset(t *testing.T, path, pattern string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", pattern,
		"-an", "-c:v", "libx264", "-threads", "1", "-g", "5", "-bf", "2", "-y", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encode browser fixture: %v (%s)", err, bytes.TrimSpace(output))
	}
}
