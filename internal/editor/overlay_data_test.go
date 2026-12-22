package editor

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestOverlayDataEndpoint(t *testing.T) {
	s := testEditor(t)
	const endpoint = "/api/overlay/data"
	const reading = `{"sensor":{"t":30.5}}`
	const body = `{"filter_id":"hud","filename":"sensor.json","data":` + reading + `}`
	check := func(req *http.Request, want int) {
		t.Helper()
		result := httptest.NewRecorder()
		s.ServeHTTP(result, req)
		if result.Code != want || strings.Contains(result.Body.String(), "sensor.json") || strings.Contains(result.Body.String(), "30.5") {
			t.Fatalf("overlay response %d, want %d or sensitive data leaked", result.Code, want)
		}
	}
	request := func(payload string) *http.Request { return localRequest(s, endpoint, []byte(payload)) }
	check(request(body), 409)
	s.gateway = &app.Gateway{}
	r := request(body)
	r.Header.Del("Authorization")
	check(r, 401)
	r = request(body)
	r.Header.Del("Origin")
	check(r, 403)
	for _, invalid := range []string{body + body, strings.Replace(body, reading, "null", 1), strings.Replace(body, reading, "[]", 1), strings.Replace(body, "sensor.json", "sensor.txt", 1), strings.Replace(body, "data", "text", 1)} {
		check(request(invalid), 400)
	}
	if app.Lite || runtime.GOOS == "windows" {
		return
	}
	// Start the normal gateway with one idle local route. The probe only
	// supplies compiled encoder metadata. No media input is opened.
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho ' V..... libx264'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte(`rtsp_listen: ` + listener.Addr().String() + `
filters:
  - id: hud
    layers:
      - {type: text, file: sensor.json, data: {field: sensor.t, min: 0}}
      - {type: text, file: existing.txt}
sources:
  - id: camera
    url: rtsp://127.0.0.1:1/input
    on_demand: true
    rtsp_outputs: [{path: /stream, username: local, password: local}]
`))
	listener.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, done := make(chan *app.Gateway, 1), make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, cfg, "test", app.Options{Serve: func(ctx context.Context, g *app.Gateway) error {
			ready <- g
			<-ctx.Done()
			return nil
		}})
	}()
	select {
	case s.gateway = <-ready:
	case err := <-done:
		t.Fatalf("startup: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("gateway startup timeout")
	}
	check(request(body), 200)
	check(request(strings.Replace(body, "sensor.json", "other.json", 1)), 422)
	check(request(strings.Replace(body, reading, `{"v":"`+strings.Repeat("X", 1024)+`"}`, 1)), 422)
	check(localRequest(s, "/api/overlay", []byte(`{"filter_id":"hud","filename":"existing.txt","text":"hello"}`)), 200)
	for filename, want := range map[string]string{"sensor.json": reading, "existing.txt": "hello"} {
		if data, err := os.ReadFile(filepath.Join(dir, filename)); err != nil || string(data) != want {
			t.Fatalf("stored content mismatch for %s: %v", filename, err)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gateway shutdown timeout")
	}
}
