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
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/assets"
	"streambridge/internal/ffmpeginfo"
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
	Frames    atomic.Uint64
	StartedAt time.Time
	RTSP      *virtualRTSPSource
}

func runTestSource(args []string) error {
	flags := flag.NewFlagSet("test-source", flag.ContinueOnError)
	listen := flags.String("listen", testSourceDefaultListen, "HTTP listen address")
	width := flags.Int("width", 640, "frame width, 64-1920")
	height := flags.Int("height", 360, "frame height, 64-1080")
	fps := flags.Int("fps", 10, "frame rate, 1-30")
	mode := flags.String("mode", "motion", "pattern: motion, colorbars, grid, calibration, gradient, timecode")
	framesDir := flags.String("frames-dir", "", "optional directory of PNG/JPEG frames to loop")
	video := flags.String("video", "", "optional validated video filename under STREAMBRIDGE_ASSETS")
	rtspListen := flags.String("rtsp-listen", "", "optional loopback RTSP/TCP listen address for a synthetic H.264 camera")
	var faults virtualRTSPPlan
	var duration time.Duration
	if !app.Lite {
		flags.Func("rtsp-fault", "loopback drill FRAME:audio-loss|video-loss|reorder|offline:DURATION|jump:OFFSET (repeat in frame order)", faults.add)
		flags.DurationVar(&duration, "rtsp-duration", 0, "wall-clock limit for an RTSP drill (1s to 1h, default 1h)")
	}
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
		return errors.New("test-source mode must be motion, colorbars, grid, calibration, gradient or timecode")
	}
	if *framesDir != "" && *video != "" {
		return errors.New("choose either --frames-dir or --video")
	}
	if !app.Lite {
		if err := faults.validate(*listen, *rtspListen, duration); err != nil {
			return err
		}
	}
	var err error
	var frames [][]byte
	if *framesDir != "" {
		frames, err = loadTestSourceFrames(*framesDir, *width, *height)
		if err != nil {
			return fmt.Errorf("load test-source frames: %w", err)
		}
	}
	if *video != "" {
		frames, err = loadTestSourceVideo(*video, *width, *height, *fps)
		if err != nil {
			return fmt.Errorf("load test-source video: %w", err)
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
		rtspSource, err = startVirtualRTSPSource(*rtspListen, accessToken, faults...)
		if err != nil {
			return fmt.Errorf("start virtual RTSP source: %w", err)
		}
		defer rtspSource.Close()
	}
	state := &testSourceState{StartedAt: time.Now(), RTSP: rtspSource}
	handler := newTestSourceHandler(testSourceConfig{Width: *width, Height: *height, FPS: *fps, Mode: *mode, Token: accessToken, Frames: frames}, state)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 30 * time.Second}
	listener, err := net.Listen("tcp4", *listen)
	if err != nil {
		return fmt.Errorf("listen test-source: %w", err)
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(faults) > 0 {
		if duration == 0 {
			duration = time.Hour
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, duration)
		defer cancel()
	}
	var publisherDone <-chan struct{}
	if rtspSource != nil {
		publisherDone = rtspSource.done
	}
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	shutdownDone := make(chan error, 1)
	go func() {
		select {
		case <-ctx.Done():
		case <-publisherDone:
		}
		// Streaming handlers can block on slow clients. Close the connections
		// to release pending writes as soon as the source times out or stops.
		shutdownDone <- server.Close()
	}()
	fmt.Printf("test source %s/stream.mjpg\n", "http://"+listener.Addr().String())
	if *token == "" {
		fmt.Printf("test source token %s\n", accessToken)
	}
	if rtspSource != nil {
		if len(faults) > 0 {
			fmt.Printf("test RTSP drill %s /test/live (H.264 + PCMA, %d events, limit %s)\n", rtspSource.Addr(), len(faults), duration)
		} else {
			fmt.Printf("test RTSP source %s /test/live (RTSP/TCP, Bearer or Digest user %s)\n", rtspSource.Addr(), virtualRTSPUsername)
		}
	}
	if len(frames) > 0 {
		fmt.Printf("test source frame loop %d files\n", len(frames))
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if err := <-shutdownDone; err != nil {
		return fmt.Errorf("close test-source: %w", err)
	}
	if rtspSource != nil {
		rtspSource.Close()
		return rtspSource.publishErr
	}
	return nil
}

var testSourceModes = map[string]bool{
	"motion": true, "colorbars": true, "grid": true, "calibration": true, "gradient": true, "timecode": true,
}

func newTestSourceToken() (string, error) {
	data := make([]byte, 18)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return "sbt-" + hex.EncodeToString(data), nil
}

func newTestSourceHandler(cfg testSourceConfig, state *testSourceState) http.Handler {
	if state.StartedAt.IsZero() {
		state.StartedAt = time.Now()
	}
	var active atomic.Int32
	mux := http.NewServeMux()
	telemetry := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/telemetry.json" && r.Header.Get("Authorization") != "Bearer "+cfg.Token {
			w.Header().Set("WWW-Authenticate", "Bearer realm=streambridge-test-source")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		payload := map[string]any{
			"running": true, "frames": state.Frames.Load(), "width": cfg.Width, "height": cfg.Height,
			"fps": cfg.FPS, "mode": cfg.Mode, "frame_count": len(cfg.Frames),
			"started_at": state.StartedAt.UTC().Format(time.RFC3339),
		}
		if !app.Lite && r.URL.Path == "/telemetry.json" && state.RTSP != nil && state.RTSP.drill != nil {
			payload["rtsp"] = state.RTSP.drillStatus()
		}
		writeTestSourceJSON(w, payload)
	}
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		telemetry(w, r)
	})
	mux.HandleFunc("/telemetry.json", telemetry)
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
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			frame := state.Frames.Add(1)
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
			if _, err := fmt.Fprintf(w, "--streambridge\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\nX-Frame-Number: %d\r\nX-Timecode: %s\r\n\r\n",
				len(jpegData), frame, testSourceTimecode(frame, cfg.FPS)); err != nil {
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
	case "calibration":
		bars := []color.RGBA{{255, 255, 255, 255}, {255, 255, 0, 255}, {0, 255, 255, 255}, {0, 255, 0, 255}, {255, 0, 255, 255}, {255, 0, 0, 255}, {0, 0, 255, 255}}
		bar := max(1, cfg.Width/len(bars))
		for i, c := range bars {
			draw.Draw(canvas, image.Rect(i*bar, 0, min(cfg.Width, (i+1)*bar), cfg.Height*2/3), &image.Uniform{C: c}, image.Point{}, draw.Src)
		}
		for x := 0; x < cfg.Width; x++ {
			gray := uint8(x * 255 / max(1, cfg.Width-1))
			shade := color.RGBA{gray, gray, gray, 255}
			draw.Draw(canvas, image.Rect(x, cfg.Height*2/3, x+1, cfg.Height), &image.Uniform{C: shade}, image.Point{}, draw.Src)
		}
		centerX, centerY := cfg.Width/2, cfg.Height/3
		draw.Draw(canvas, image.Rect(centerX-1, 0, centerX+2, cfg.Height*2/3), &image.Uniform{C: color.Black}, image.Point{}, draw.Src)
		draw.Draw(canvas, image.Rect(0, centerY-1, cfg.Width, centerY+2), &image.Uniform{C: color.Black}, image.Point{}, draw.Src)
	case "gradient":
		for x := 0; x < cfg.Width; x++ {
			value := uint8(x * 255 / max(1, cfg.Width-1))
			for y := 0; y < cfg.Height; y++ {
				blue := uint8(y * 255 / max(1, cfg.Height-1))
				canvas.SetRGBA(x, y, color.RGBA{R: value, G: uint8((int(value) + int(blue)) / 2), B: blue, A: 255})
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
	if cfg.Mode == "timecode" {
		drawTestTimecode(canvas, testSourceTimecode(frame, cfg.FPS))
	}
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, canvas, &jpeg.Options{Quality: 75}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func testSourceTimecode(frame uint64, fps int) string {
	framesPerDay := uint64(24 * 60 * 60 * fps)
	frame %= framesPerDay
	withinDay := frame / uint64(fps)
	return fmt.Sprintf("%02d:%02d:%02d:%02d", withinDay/3600, withinDay/60%60, withinDay%60, frame%uint64(fps))
}

// loadTestSourceVideo converts one validated local video to at most 64 shared
// JPEG frames at startup. The only steady cost is the same bounded JPEG set
// already used by --frames-dir. FFmpeg and the staged input are gone before
// the listener starts serving subscribers.
func loadTestSourceVideo(name string, width, height, fps int) ([][]byte, error) {
	if !assets.Enabled {
		return nil, errors.New("video test sources require the Standard edition")
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		return nil, errors.New("set STREAMBRIDGE_ASSETS to a controlled local directory")
	}
	defer catalog.Close()
	handle, err := catalog.OpenVideo(context.Background(), name)
	if err != nil {
		return nil, errors.New("select a validated video from STREAMBRIDGE_ASSETS")
	}
	defer handle.Close()
	ffmpeg, err := ffmpeginfo.Executable()
	if err != nil {
		return nil, errors.New("a local FFmpeg executable is required for video decoding")
	}

	directory, err := os.MkdirTemp("", "streambridge-test-video-")
	if err != nil {
		return nil, errors.New("create private video staging directory")
	}
	defer os.RemoveAll(directory)
	inputName := "sample" + filepath.Ext(name)
	stagedPath := filepath.Join(directory, inputName)
	staged, err := os.OpenFile(stagedPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, errors.New("stage validated local video")
	}
	_, copyErr := io.Copy(staged, io.LimitReader(handle.File, assets.MaxVideoBytes+1))
	closeErr := staged.Close()
	if copyErr != nil || closeErr != nil {
		return nil, errors.New("copy validated local video into private staging")
	}
	info, err := os.Stat(stagedPath)
	if err != nil || info.Size() != handle.Metadata.SizeBytes || info.Size() > assets.MaxVideoBytes {
		return nil, errors.New("validated local video changed while staging")
	}
	frames := int(handle.Metadata.VideoDurationSeconds * float64(fps))
	if frames == 0 {
		frames = int(handle.Metadata.DurationSeconds * float64(fps))
	}
	frames = min(testSourceMaxFrames, max(2, frames))
	filter := fmt.Sprintf("fps=%d,scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black", fps, width, height, width, height)
	_, input := assets.VideoInput(inputName)
	args := []string{"-hide_banner", "-v", "error", "-nostdin", "-threads", "1", "-filter_threads", "1", "-stream_loop", "-1"}
	args = append(args, input...)
	args = append(args, "-an", "-sn", "-dn", "-vf", filter, "-frames:v", fmt.Sprint(frames),
		"-threads", "1", "-c:v", "mjpeg", "-q:v", "5", "-f", "mpjpeg", "-boundary_tag", "ffmpeg", "pipe:1")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, ffmpeg, args...)
	command.Dir = directory
	command.Env = ffmpeginfo.ChildEnv()
	command.WaitDelay = 250 * time.Millisecond
	command.Stderr = io.Discard
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, errors.New("start bounded video conversion")
	}
	if err := command.Start(); err != nil {
		return nil, errors.New("start bounded video conversion")
	}
	reader := multipart.NewReader(stdout, "ffmpeg")
	result := make([][]byte, 0, frames)
	total := 0
	decodeErr := error(nil)
	for len(result) < frames {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || !strings.EqualFold(part.Header.Get("Content-Type"), "image/jpeg") {
			decodeErr = errors.New("invalid video decoder output")
			break
		}
		data, readErr := io.ReadAll(io.LimitReader(part, testSourceMaxFrameBytes+1))
		closeErr := part.Close()
		if readErr != nil || closeErr != nil || len(data) == 0 || len(data) > testSourceMaxFrameBytes || total+len(data) > testSourceMaxTotalBytes {
			decodeErr = errors.New("video frames exceeded the memory budget")
			break
		}
		total += len(data)
		result = append(result, data)
	}
	if decodeErr != nil {
		_ = command.Process.Kill()
	}
	if err := command.Wait(); decodeErr == nil && err != nil {
		decodeErr = errors.New("local video decoding failed")
	}
	if len(result) == 0 {
		return nil, errors.New("local video did not produce a decodable frame")
	}
	if decodeErr != nil {
		return nil, decodeErr
	}
	return result, nil
}

var testDigitRows = [10][7]uint8{
	{14, 17, 19, 21, 25, 17, 14}, {4, 12, 4, 4, 4, 4, 14}, {14, 17, 1, 2, 4, 8, 31},
	{30, 1, 1, 14, 1, 1, 30}, {2, 6, 10, 18, 31, 2, 2}, {31, 16, 16, 30, 1, 1, 30},
	{14, 16, 16, 30, 17, 17, 14}, {31, 1, 2, 4, 8, 8, 8}, {14, 17, 17, 14, 17, 17, 14},
	{14, 17, 17, 15, 1, 1, 14},
}

func drawTestTimecode(dst draw.Image, text string) {
	if len(text) == 0 {
		return
	}
	bounds := dst.Bounds()
	scale := max(1, min(4, bounds.Dx()/(len(text)*6+4), bounds.Dy()/14))
	width, height := (len(text)*6+4)*scale, 11*scale
	left := max(2*scale, (bounds.Dx()-width)/2)
	top := max(2*scale, bounds.Dy()/24)
	draw.Draw(dst, image.Rect(left, top, min(bounds.Max.X, left+width), min(bounds.Max.Y, top+height)), &image.Uniform{C: color.Black}, image.Point{}, draw.Src)
	x := left + 2*scale
	for _, character := range text {
		if character == ':' {
			for _, y := range []int{3, 7} {
				draw.Draw(dst, image.Rect(x+2*scale, top+y*scale, x+3*scale, top+(y+1)*scale), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
			}
		} else if character >= '0' && character <= '9' {
			rows := testDigitRows[character-'0']
			for y, row := range rows {
				for bit := 0; bit < 5; bit++ {
					if row&(1<<uint(4-bit)) != 0 {
						rect := image.Rect(x+bit*scale, top+2*scale+y*scale, x+(bit+1)*scale, top+2*scale+(y+1)*scale)
						draw.Draw(dst, rect, &image.Uniform{C: color.White}, image.Point{}, draw.Src)
					}
				}
			}
		}
		x += 6 * scale
	}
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
