package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	testSourceDefaultListen = "127.0.0.1:8090"
	testSourceMaxClients    = 4
)

type testSourceConfig struct {
	Width  int
	Height int
	FPS    int
	Mode   string
	Token  string
}

type testSourceState struct {
	Frames atomic.Uint64
}

func runTestSource(args []string) error {
	flags := flag.NewFlagSet("test-source", flag.ContinueOnError)
	listen := flags.String("listen", testSourceDefaultListen, "HTTP listen address")
	width := flags.Int("width", 640, "frame width, 64-1920")
	height := flags.Int("height", 360, "frame height, 64-1080")
	fps := flags.Int("fps", 10, "frame rate, 1-30")
	mode := flags.String("mode", "motion", "pattern: motion, colorbars, grid, timecode")
	token := flags.String("token", "", "optional fixed bearer token")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments after flags")
	}
	if *width < 64 || *width > 1920 || *height < 64 || *height > 1080 || *fps < 1 || *fps > 30 {
		return errors.New("test-source width must be 64-1920, height 64-1080 and fps 1-30")
	}
	if !testSourceModes[*mode] {
		return errors.New("test-source mode must be motion, colorbars, grid or timecode")
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || net.ParseIP(host) == nil || net.ParseIP(host).To4() == nil {
		return errors.New("test-source listen must be an IPv4 literal with port")
	}
	accessToken := *token
	if accessToken == "" {
		accessToken, err = newTestSourceToken()
		if err != nil {
			return fmt.Errorf("generate test-source token: %w", err)
		}
	}
	if len(accessToken) < 8 || len(accessToken) > 128 || strings.IndexFunc(accessToken, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return errors.New("test-source token must be 8-128 printable ASCII characters")
	}
	state := &testSourceState{}
	handler := newTestSourceHandler(testSourceConfig{Width: *width, Height: *height, FPS: *fps, Mode: *mode, Token: accessToken}, state)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 30 * time.Second}
	listener, err := net.Listen("tcp4", *listen)
	if err != nil {
		return fmt.Errorf("listen test-source: %w", err)
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	fmt.Printf("test source %s/stream.mjpg\n", "http://"+listener.Addr().String())
	fmt.Printf("test source token %s\n", accessToken)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

var testSourceModes = map[string]bool{"motion": true, "colorbars": true, "grid": true, "timecode": true}

func newTestSourceToken() (string, error) {
	data := make([]byte, 18)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return "sbt-" + hex.EncodeToString(data), nil
}

func newTestSourceHandler(cfg testSourceConfig, state *testSourceState) http.Handler {
	var active atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		writeTestSourceJSON(w, map[string]any{"running": true, "frames": state.Frames.Load(), "width": cfg.Width, "height": cfg.Height, "fps": cfg.FPS, "mode": cfg.Mode})
	})
	mux.HandleFunc("/stream.mjpg", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cfg.Token {
			w.Header().Set("WWW-Authenticate", "Bearer realm=streambridge-test-source")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if active.Add(1) > testSourceMaxClients {
			active.Add(-1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer active.Add(-1)
		streamTestSource(w, r, cfg, state)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func streamTestSource(w http.ResponseWriter, r *http.Request, cfg testSourceConfig, state *testSourceState) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=streambridge")
	ticker := time.NewTicker(time.Second / time.Duration(cfg.FPS))
	defer ticker.Stop()
	var frame uint64
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			frame++
			jpegData, err := testSourceJPEG(cfg, frame)
			if err != nil {
				return
			}
			state.Frames.Add(1)
			if _, err := fmt.Fprintf(w, "--streambridge\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(jpegData)); err != nil {
				return
			}
			if _, err := w.Write(jpegData); err != nil {
				return
			}
			if _, err := io.WriteString(w, "\r\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func testSourceJPEG(cfg testSourceConfig, frame uint64) ([]byte, error) {
	canvas := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	fill := func(c color.RGBA) { draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src) }
	switch cfg.Mode {
	case "colorbars":
		colors := []color.RGBA{{220, 60, 60, 255}, {230, 180, 50, 255}, {70, 180, 100, 255}, {55, 120, 210, 255}, {160, 80, 190, 255}}
		bar := max(1, cfg.Width/len(colors))
		for i, c := range colors {
			draw.Draw(canvas, image.Rect(i*bar, 0, min(cfg.Width, (i+1)*bar), cfg.Height), &image.Uniform{C: c}, image.Point{}, draw.Src)
		}
	case "grid":
		fill(color.RGBA{18, 38, 53, 255})
		for x := 0; x < cfg.Width; x += max(16, cfg.Width/16) {
			for y := 0; y < cfg.Height; y += max(16, cfg.Height/12) {
				if (x/max(16, cfg.Width/16)+y/max(16, cfg.Height/12)+int(frame))%2 == 0 {
					draw.Draw(canvas, image.Rect(x, y, min(cfg.Width, x+2), min(cfg.Height, y+2)), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
				}
			}
		}
	default:
		fill(color.RGBA{17, 38, 53, 255})
		barWidth := max(24, cfg.Width/8)
		x := int(frame%uint64(cfg.Width+barWidth)) - barWidth
		draw.Draw(canvas, image.Rect(x, 0, min(cfg.Width, x+barWidth), cfg.Height), &image.Uniform{C: color.RGBA{20, 190, 165, 255}}, image.Point{}, draw.Src)
		if cfg.Mode == "timecode" {
			for i := 0; i < 8; i++ {
				width := max(8, cfg.Width/20)
				x := (i * width * 2) + int(frame%uint64(width))
				draw.Draw(canvas, image.Rect(x, cfg.Height/3, min(cfg.Width, x+width), cfg.Height*2/3), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
			}
		}
	}
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, canvas, &jpeg.Options{Quality: 75}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeTestSourceJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}
