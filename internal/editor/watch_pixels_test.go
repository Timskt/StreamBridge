//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// A file update alone cannot prove that the expired reading left the picture.
func TestWatchedVariablePixels(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "")
	t.Setenv("STREAMBRIDGE_FFMPEG", "")
	frames, format := movingFixture(t, "testsrc2=size=320x180:rate=10:duration=8,drawbox=x=0:y=0:w=320:h=80:color=black:t=fill")
	url, camera := startDirectorCamera(t, format, frames)
	web := testEditor(t)
	port := loopbackPort(t)
	selector := &config.OverlayData{Field: "value", Variable: "web:count"}
	cfg := config.Config{RTSPListen: fmt.Sprintf("127.0.0.1:%d", port), LogLevel: "error",
		Filters: []config.Filter{{ID: "hud", Width: 320, Height: 180, FPS: 10, GOP: 10, BitrateKbps: 500, Layers: []config.FilterLayer{{Type: "text", File: "count.json", Data: selector, X: 10, Y: 8, Size: 36, Color: "#ffffff"}}}},
		Sources: []config.Source{{ID: "cam", URL: url, RTSPTransport: "tcp", OnDemand: true, RTSPOutputs: []config.RTSPOutput{{Path: "live", Username: "reader", Password: "local-test-password", Filter: "hud"}}}}}
	save := func() {
		t.Helper()
		if err := atomicPrivateWrite(web.path, historyYAML(t, cfg)); err != nil {
			t.Fatal(err)
		}
	}
	save()
	initial, err := config.Load(web.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "count.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan *app.Gateway, 1)
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, initial, "test", app.Options{WatchPath: web.path, Serve: func(ctx context.Context, g *app.Gateway) error { ready <- g; return web.Run(ctx, g) }})
	}()
	defer cancel()
	var gateway *app.Gateway
	select {
	case gateway = <-ready:
	case err := <-done:
		t.Fatalf("gateway: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("startup timed out")
	}
	var video bytes.Buffer
	reader, samples := readDirectorRendition(t, port, &video)
	defer reader.Close()
	var previous directorFrameSample
	var longest time.Duration
	count := 0
	collect := func(n int) {
		t.Helper()
		for range n {
			select {
			case frame := <-samples:
				if count > 0 {
					if int32(frame.ts-previous.ts) <= 0 {
						t.Fatal("RTP timestamp regressed")
					}
					longest = max(longest, frame.at.Sub(previous.at))
				}
				previous = frame
				count++
			case <-time.After(5 * time.Second):
				t.Fatal("no rendition frames")
			}
		}
	}
	collect(10)
	set := func(value, ttl int) {
		t.Helper()
		body := fmt.Sprintf(`{"operation":"set","namespace":"business","key":"count","type":"number","value":%d,"ttl_seconds":%d}`, value, ttl)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, web.Address()+"/api/variables", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = variableRequest(web, http.MethodPost, "/api/variables", body).Header
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("variable request: %d", resp.StatusCode)
		}
	}
	set(888888, 60)
	selector.Variable = "business:count"
	cfg.Filters[0].Layers[0].Group = "telemetry"
	save()
	collect(40)
	set(8, 2)
	collect(40)
	status := gateway.ProcessingStatus()
	reader.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown timed out")
	}
	if err := camera.waitForNoSessions(3 * time.Second); err != nil {
		t.Fatal(err)
	}
	decode := exec.CommandContext(t.Context(), "ffmpeg", "-loglevel", "error", "-f", "h264", "-i", "pipe:0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	decode.Stdin = &video
	pixels, err := decode.Output()
	if err != nil {
		t.Fatal(err)
	}
	const size = 320 * 180
	if len(pixels) < count*size {
		t.Fatalf("decoded %d frames, received %d", len(pixels)/size, count)
	}
	changes := 0
	for i := range count {
		frame := pixels[i*size : (i+1)*size]
		if i > 0 && !bytes.Equal(frame[320*90:], pixels[(i-1)*size+320*90:i*size]) {
			changes++
		}
		bright := 0
		for _, p := range frame[0 : 320*75] {
			if p > 170 {
				bright++
			}
		}
		switch {
		case i < 8 || i >= 82:
			if bright > 5 {
				t.Fatalf("stale overlay on frame %d: %d pixels", i, bright)
			}
		case i >= 42 && i < 50:
			if bright < 450 {
				t.Fatalf("missing rebound text on frame %d: %d pixels", i, bright)
			}
		case i >= 60 && i < 66:
			if bright < 40 || bright > 400 {
				t.Fatalf("live update on frame %d: %d pixels", i, bright)
			}
		}
	}
	if len(status) != 1 {
		t.Fatalf("got %d processing branches", len(status))
	}
	t.Logf("frames=%d changed=%d max_gap=%v plays=%d encoder_starts=%d", count, changes, longest, camera.plays.Load(), status[0].Starts)
	if changes < count-3 || longest > time.Second || camera.plays.Load() != 1 || status[0].Starts != 1 {
		t.Fatal("playback interrupted during variable rebind")
	}
}
