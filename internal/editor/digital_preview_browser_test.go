//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
)

// Use only an in-process loopback camera and random per-run accounts. The
// browser checks decoded pixels and controls the actual director and readers.
func TestDigitalPreviewBrowserAgainstLiveGateway(t *testing.T) {
	runDigitalPreviewBrowser(t, false)
}

func TestDigitalPresetBrowserAgainstLiveGateway(t *testing.T) {
	runDigitalPreviewBrowser(t, true)
}

func runDigitalPreviewBrowser(t *testing.T, library bool) {
	t.Helper()
	if os.Getenv("STREAMBRIDGE_DIGITAL_PREVIEW_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_DIGITAL_PREVIEW_BROWSER=1 for Chromium and a loopback camera")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	url, camera := topologyCamera(t)
	web := testEditor(t)
	web.readOnlyCode = rand.Text()
	cfg := config.Config{
		LogLevel: "error", FilterMaxWorkers: 1,
		Filters: []config.Filter{{
			ID: "privacy", GOP: 5, BitrateKbps: 480,
			Layers: []config.FilterLayer{{Type: "mask", Width: 64, Height: 48}},
			DirectorScenes: []config.DirectorScene{{ID: "corner", Name: "入口特写", Audio: "camera",
				Layers: []config.FilterLayer{{Type: "crop", Width: 128, Height: 80}}}},
		}},
		Sources: []config.Source{{
			ID: "cam", URL: url, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 6,
			QueueSize: 8, QueueMaxKiB: 512, QueueMaxMS: 500, MaxSessions: 3,
			History: config.HistoryConfig{Enabled: true, Seconds: 30, MaxMiB: 8, MaxFrames: 500},
			RTSPOutputs: []config.RTSPOutput{
				{Path: "wide", Username: "fixture", Password: rand.Text()},
				{Path: "protected", Username: "fixture", Password: rand.Text(), Filter: "privacy"},
			},
			VirtualChannels: []config.VirtualChannel{{
				ID: "door", Name: "入口", X: 80, Y: 40, Width: 160, Height: 100, Filter: "privacy",
			}},
		}},
	}
	args := []string{filepath.Join("..", "..", "scripts", "digital-preview-live-smoke.cjs")}
	if library {
		args = append(args, "--library")
		// Only the protected output owns this template. A white rim behind
		// the black mask makes all four crop edges independently measurable.
		source := &cfg.Sources[0]
		source.RTSPOutputs = source.RTSPOutputs[1:]
		source.VirtualChannels = nil
		source.History = config.HistoryConfig{}
		cfg.Filters[0].Layers = []config.FilterLayer{
			{Type: "mask", X: 40, Y: 24, Width: 80, Height: 64, Color: "#ffffff"},
			{Type: "mask", X: 48, Y: 32, Width: 64, Height: 48},
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, cfg)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("gateway failed to release workers")
		}
	}()
	browserCtx, stop := context.WithTimeout(ctx, 60*time.Second)
	defer stop()
	cmd := exec.CommandContext(browserCtx, "node", args...)
	cmd.Env = append(browserProcessEnv(), "STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code,
		"STREAMBRIDGE_VIEWER_CODE="+web.readOnlyCode, "STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")))
	out, err := cmd.CombinedOutput()
	safe := strings.NewReplacer(web.code, "[redacted]", web.readOnlyCode, "[redacted]")
	t.Log(safe.Replace(string(out)))
	if err != nil {
		t.Fatalf("digital view browser: %v", err)
	}
	if camera.plays.Load() != 1 {
		t.Fatalf("expected one camera PLAY, got %d", camera.plays.Load())
	}
	if err := camera.waitForNoSessions(14 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "preview, history or output workers not released", 5*time.Second, func() bool {
		if !web.replayMu.TryLock() {
			return false
		}
		web.replayMu.Unlock()
		decoders := web.previewSlots.snapshot()
		limit := gateway.FilterLimitStatus()
		workers := gateway.ProcessingStatus()
		if decoders.Active != 0 || decoders.Viewers != 0 || limit.Active != 0 || limit.Waiting != 0 || len(workers) != 1+len(cfg.Sources[0].VirtualChannels) {
			return false
		}
		for _, branch := range workers {
			if branch.PID != 0 || branch.State != "idle" || branch.Starts == 0 || branch.InputQueue.QueuedFrames != 0 {
				return false
			}
		}
		for _, source := range gateway.Monitor.Current().Sources {
			if source.Sessions != 0 || source.PSQueue.QueuedFrames != 0 || source.AUQueue.QueuedFrames != 0 {
				return false
			}
		}
		return true
	})
	t.Log("one RTSP PLAY, no remaining camera sessions, queued frames, active encoders or preview decoders")
}
