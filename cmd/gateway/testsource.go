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
	_ "image/png"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	testSourceDefaultListen = "127.0.0.1:8090"
	testSourceMaxClients    = 4
	testSourceMaxFrames     = 64
	testSourceMaxFrameBytes = 8 << 20
	testSourceMaxTotalBytes = 32 << 20
)

type testSourceConfig struct {
	Width  int
	Height int
	FPS    int
	Mode   string
	Token  string
	Frames [][]byte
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
	framesDir := flags.String("frames-dir", "", "optional directory of PNG/JPEG frames to loop")
	rtspListen := flags.String("rtsp-listen", "", "optional loopback RTSP/TCP listen address for a synthetic H.264 camera")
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
	var err error
	var frames [][]byte
	if *framesDir != "" {
		frames, err = loadTestSourceFrames(*framesDir, *width, *height)
		if err != nil {
			return fmt.Errorf("load test-source frames: %w", err)
		}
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
	var rtspSource *virtualRTSPSource
	if *rtspListen != "" {
		rtspSource, err = startVirtualRTSPSource(*rtspListen, accessToken)
		if err != nil {
			return fmt.Errorf("start virtual RTSP source: %w", err)
		}
		defer rtspSource.Close()
	}
	state := &testSourceState{}
	handler := newTestSourceHandler(testSourceConfig{Width: *width, Height: *height, FPS: *fps, Mode: *mode, Token: accessToken, Frames: frames}, state)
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
	if rtspSource != nil {
		fmt.Printf("test RTSP source rtsp://%s/test/live (RTSP/TCP, Bearer or Digest user %s)\n", rtspSource.Addr(), virtualRTSPUsername)
	}
	if len(frames) > 0 {
		fmt.Printf("test source frame loop %d files\n", len(frames))
	}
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
		writeTestSourceJSON(w, map[string]any{"running": true, "frames": state.Frames.Load(), "width": cfg.Width, "height": cfg.Height, "fps": cfg.FPS, "mode": cfg.Mode, "frame_count": len(cfg.Frames)})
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
			var jpegData []byte
			var err error
			if len(cfg.Frames) > 0 {
				jpegData = cfg.Frames[(frame-1)%uint64(len(cfg.Frames))]
			} else {
				jpegData, err = testSourceJPEG(cfg, frame)
				if err != nil {
					return
				}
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

// loadTestSourceFrames reads a bounded, lexicographically ordered image set.
// Images are normalized to the configured canvas once at startup, then shared
// read-only by all clients. This keeps the stream loop allocation-free for
// file-backed test sources and prevents an accidental large directory from
// becoming an unbounded memory cache.
func loadTestSourceFrames(dir string, width, height int) ([][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, min(len(entries), testSourceMaxFrames))
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
			continue
		}
		paths = append(paths, filepath.Join(dir, entry.Name()))
	}
	if len(paths) == 0 {
		return nil, errors.New("frames directory contains no PNG or JPEG files")
	}
	if len(paths) > testSourceMaxFrames {
		return nil, fmt.Errorf("frames directory contains more than %d PNG/JPEG files", testSourceMaxFrames)
	}
	sort.Strings(paths)
	frames := make([][]byte, 0, len(paths))
	var inputBytes, outputBytes int
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(io.LimitReader(file, testSourceMaxFrameBytes+1))
		closeErr := file.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(data) > testSourceMaxFrameBytes {
			return nil, fmt.Errorf("%s exceeds %d MiB", filepath.Base(path), testSourceMaxFrameBytes>>20)
		}
		inputBytes += len(data)
		if inputBytes > testSourceMaxTotalBytes {
			return nil, fmt.Errorf("frame set exceeds %d MiB", testSourceMaxTotalBytes>>20)
		}
		source, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", filepath.Base(path), err)
		}
		if source.Bounds().Dx() < 1 || source.Bounds().Dy() < 1 || source.Bounds().Dx() > 8192 || source.Bounds().Dy() > 8192 {
			return nil, fmt.Errorf("%s has unsupported dimensions", filepath.Base(path))
		}
		canvas := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.RGBA{0, 0, 0, 255}}, image.Point{}, draw.Src)
		fitImage(canvas, source)
		var encoded bytes.Buffer
		if err := jpeg.Encode(&encoded, canvas, &jpeg.Options{Quality: 75}); err != nil {
			return nil, fmt.Errorf("encode %s: %w", filepath.Base(path), err)
		}
		outputBytes += encoded.Len()
		if outputBytes > testSourceMaxTotalBytes {
			return nil, fmt.Errorf("normalized frame set exceeds %d MiB", testSourceMaxTotalBytes>>20)
		}
		frames = append(frames, append([]byte(nil), encoded.Bytes()...))
	}
	return frames, nil
}

func fitImage(dst draw.Image, src image.Image) {
	dstBounds := dst.Bounds()
	srcBounds := src.Bounds()
	if srcBounds.Dx() <= 0 || srcBounds.Dy() <= 0 {
		return
	}
	// Keep the implementation dependency-free. Nearest-neighbor sampling is
	// adequate for a deterministic test source and avoids a second image cache.
	for y := dstBounds.Min.Y; y < dstBounds.Max.Y; y++ {
		sy := srcBounds.Min.Y + (y-dstBounds.Min.Y)*srcBounds.Dy()/dstBounds.Dy()
		for x := dstBounds.Min.X; x < dstBounds.Max.X; x++ {
			sx := srcBounds.Min.X + (x-dstBounds.Min.X)*srcBounds.Dx()/dstBounds.Dx()
			dst.Set(x, y, src.At(sx, sy))
		}
	}
}

func writeTestSourceJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}
