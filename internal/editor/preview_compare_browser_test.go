package editor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// TestFilterPreviewCompareAgainstLiveGateway uses one local synthetic camera,
// Chromium, the real Standard editor, and a persistent RTSP output reader.
func TestFilterPreviewCompareAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_PREVIEW_COMPARE_BROWSER") != "1" || app.Lite {
		t.Skip("set STREAMBRIDGE_PREVIEW_COMPARE_BROWSER=1 with Standard to run the integration")
	}
	for _, name := range []string{"node", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is required for the real-browser integration", name)
		}
	}
	frames, videoFormat := movingFixture(t, "testsrc2=size=320x180:rate=10:duration=8,drawbox=x=0:y=0:w=60:h=52:color=yellow:t=fill")
	for _, mode := range []string{"webcodecs", "mjpeg"} {
		t.Run(mode, func(t *testing.T) { testFilterPreviewCompare(t, mode, frames, videoFormat) })
	}
}

func testFilterPreviewCompare(t *testing.T, mode string, frames [][][]byte, videoFormat *format.H264) {
	t.Helper()
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	cameraURL, camera := startDirectorCamera(t, videoFormat, frames)
	webPort, rtspPort := loopbackPort(t), loopbackPort(t)
	code := randomLocalID(t)
	configPath := filepath.Join(t.TempDir(), "gateway.yaml")
	web, err := ListenWithCode(configPath, webPort, code)
	if err != nil {
		t.Fatal("start local editor")
	}
	t.Cleanup(func() { _ = web.Close() })
	alternate := config.Filter{ID: "alternate", Width: 320, Height: 180, FPS: 10, GOP: 10, BitrateKbps: 700,
		Layers: []config.FilterLayer{{Type: "box", X: 90, Y: 50, Width: 100, Height: 60, Size: 30, Color: "#2020ff"}}}
	main := alternate
	main.ID = "main"
	main.Layers = []config.FilterLayer{{Type: "box", X: 90, Y: 50, Width: 100, Height: 60, Size: 30, Color: "#20ff20"}}
	cfg := config.Config{
		RTSPListen: fmt.Sprintf("127.0.0.1:%d", rtspPort), LogLevel: "error", FilterMaxWorkers: 2,
		Filters: []config.Filter{main, alternate},
		Sources: []config.Source{{ID: "cam", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "live", Username: "reader", Password: "local-test-password", Filter: "main"}}}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal("encode local configuration")
	}
	parsed, err := config.Parse(raw)
	if err != nil {
		t.Fatalf("parse local configuration: %v", err)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatalf("validate local configuration: %v", err)
	}
	if err := os.WriteFile(configPath, raw, 0600); err != nil {
		t.Fatal("write local configuration")
	}
	ctx, stop := context.WithCancel(t.Context())
	appDone := make(chan error, 1)
	go func() {
		appDone <- app.RunWithOptions(ctx, parsed, "preview-compare-browser-test", app.Options{Serve: web.Run})
	}()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-appDone:
			if err != nil {
				t.Errorf("local gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("local gateway did not release workers")
		}
	})
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := client.Get(web.Address())
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("local editor did not become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}

	var captured bytes.Buffer
	reader, samples := readDirectorRendition(t, rtspPort, &captured)
	t.Cleanup(reader.Close)
	if err := waitForChangingRendition(samples, 5*time.Second); err != nil {
		t.Fatalf("output startup: %v", err)
	}
	monitor := watchDirectorRendition(samples)
	t.Cleanup(monitor.close)
	processCtx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "preview-compare-smoke.cjs"))
	command.Env = append(os.Environ(),
		"STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+code, "STREAMBRIDGE_COMPARE_MODE="+mode,
		"STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")))
	output, err := command.CombinedOutput()
	result := strings.TrimSpace(strings.ReplaceAll(string(output), code, "[redacted local test code]"))
	if err != nil {
		t.Fatalf("real-browser comparison: %v\n%s", err, result)
	}
	t.Log(result)
	if err = monitor.waitForFrames(monitor.snapshot().frames+12, 12, 4*time.Second); err != nil {
		t.Fatalf("formal output did not continue after the preview closed: %v", err)
	}
	idleSince := time.Now()
	reader.Close()
	media := monitor.snapshot()
	if media.maxGap > 2*time.Second {
		t.Fatalf("formal RTSP output gap %s while editing", media.maxGap.Round(time.Millisecond))
	}
	if plays := camera.plays.Load(); plays != 1 {
		t.Fatalf("preview duplicated camera pulls: %d PLAY requests", plays)
	}
	checkFormalComparisonPixels(t, captured.Bytes())
	// The output route holds its upstream for a ten-second reconnect grace
	// before the source starts its own one-second on-demand idle timer.
	if err := camera.waitForNoSessions(15 * time.Second); err != nil {
		t.Error(err)
	} else {
		t.Logf("camera released %s after the formal RTSP reader closed", time.Since(idleSince).Round(time.Millisecond))
	}
	t.Logf("one camera pull, formal RTSP %d access units, %d distinct payloads, maximum gap %s", media.frames, media.unique, media.maxGap.Round(time.Millisecond))
}

func checkFormalComparisonPixels(t *testing.T, payload []byte) {
	t.Helper()
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0",
		"-filter_threads", "1", "-vf", "crop=8:8:130:75,scale=1:1", "-threads", "1", "-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = bytes.NewReader(payload)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("decode captured formal RTSP H.264: %v", err)
	}
	green, red := 0, 0
	if len(output)%3 != 0 {
		t.Fatal("incomplete RGB sample from FFmpeg")
	}
	for pixel := range slices.Chunk(output, 3) {
		switch r, g, b := pixel[0], pixel[1], pixel[2]; {
		case r < 110 && g > 160 && b < 110 && red == 0:
			green++
		case r > 160 && g < 110 && b < 110:
			red++
		default:
			t.Fatalf("unexpected formal RTSP color after %d green / %d red frames: %v", green, red, pixel)
		}
	}
	if green < 20 || red < 10 {
		t.Fatalf("formal RTSP decoded %d frames before / %d after apply", green, red)
	}
	t.Logf("FFmpeg decoded formal RTSP %d original green frames followed by %d applied red frames", green, red)
}
