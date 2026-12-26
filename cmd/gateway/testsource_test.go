package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/assets"
)

func TestTestSourceAuthHealthAndChangingFrames(t *testing.T) {
	state := &testSourceState{}
	handler := newTestSourceHandler(testSourceConfig{Width: 96, Height: 64, FPS: 20, Mode: "motion", Token: "test-token"}, state)
	server := httptest.NewServer(handler)
	defer server.Close()
	response, err := http.Get(server.URL + "/stream.mjpg")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		response.Body.Close()
		t.Fatalf("unauthorized stream status %d", response.StatusCode)
	}
	response.Body.Close()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/stream.mjpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer test-token")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized stream status %d", response.StatusCode)
	}
	contentType := response.Header.Get("Content-Type")
	const prefix = "multipart/x-mixed-replace; boundary="
	if len(contentType) <= len(prefix) || contentType[:len(prefix)] != prefix {
		t.Fatalf("unexpected content type %q", contentType)
	}
	reader := multipart.NewReader(response.Body, contentType[len(prefix):])
	first, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	firstPayload, err := io.ReadAll(first)
	if err != nil {
		t.Fatal(err)
	}
	second, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	secondPayload, err := io.ReadAll(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstPayload) == string(secondPayload) || state.Frames.Load() < 2 {
		t.Fatal("test source did not produce changing frames")
	}
	health, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("health status %d", health.StatusCode)
	}
	var summary map[string]any
	if err := json.NewDecoder(health.Body).Decode(&summary); err != nil {
		t.Fatal(err)
	}
	if summary["running"] != true || summary["mode"] != "motion" {
		t.Fatalf("unexpected health summary: %+v", summary)
	}
}

func TestTestSourceFrameDirectoryLoopsAndNormalizes(t *testing.T) {
	dir := t.TempDir()
	writePNG := func(name string, c color.RGBA) {
		imageData := image.NewRGBA(image.Rect(0, 0, 4, 3))
		for y := 0; y < imageData.Bounds().Dy(); y++ {
			for x := 0; x < imageData.Bounds().Dx(); x++ {
				imageData.SetRGBA(x, y, c)
			}
		}
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(file, imageData); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writePNG("02-second.png", color.RGBA{20, 200, 80, 255})
	writePNG("01-first.png", color.RGBA{200, 40, 60, 255})
	if err := os.WriteFile(filepath.Join(dir, "ignored.txt"), []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	frames, err := loadTestSourceFrames(dir, 32, 24)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("got %d frames, want 2", len(frames))
	}
	if bytes.Equal(frames[0], frames[1]) {
		t.Fatal("different source images encoded to the same frame")
	}
	for i, data := range frames {
		decoded, format, err := image.Decode(bytes.NewReader(data))
		if err != nil || format != "jpeg" {
			t.Fatalf("frame %d decode format=%q err=%v", i, format, err)
		}
		if decoded.Bounds().Dx() != 32 || decoded.Bounds().Dy() != 24 {
			t.Fatalf("frame %d dimensions %v, want 32x24", i, decoded.Bounds())
		}
		if len(data) == 0 {
			t.Fatalf("frame %d is empty", i)
		}
	}
	state := &testSourceState{}
	handler := newTestSourceHandler(testSourceConfig{Width: 32, Height: 24, FPS: 60, Mode: "motion", Token: "test-token", Frames: frames}, state)
	server := httptest.NewServer(handler)
	defer server.Close()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/stream.mjpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer test-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	contentType := response.Header.Get("Content-Type")
	const prefix = "multipart/x-mixed-replace; boundary="
	reader := multipart.NewReader(response.Body, contentType[len(prefix):])
	first, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	firstPayload, err := io.ReadAll(first)
	if err != nil {
		t.Fatal(err)
	}
	second, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	secondPayload, err := io.ReadAll(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstPayload, frames[0]) || !bytes.Equal(secondPayload, frames[1]) {
		t.Fatal("file loop did not preserve lexicographic frame order")
	}
}

func TestTestSourceTelemetryAndFrameIdentity(t *testing.T) {
	state := &testSourceState{StartedAt: time.Now()}
	handler := newTestSourceHandler(testSourceConfig{Width: 96, Height: 64, FPS: 30, Mode: "motion", Token: "test-token"}, state)
	server := httptest.NewServer(handler)
	defer server.Close()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/stream.mjpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer test-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	boundary := strings.TrimPrefix(response.Header.Get("Content-Type"), "multipart/x-mixed-replace; boundary=")
	reader := multipart.NewReader(response.Body, boundary)
	for want := int64(1); want <= 2; want++ {
		part, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		if part.Header.Get("X-Frame-Number") != fmt.Sprint(want) {
			t.Fatalf("frame number=%q", part.Header.Get("X-Frame-Number"))
		}
		if part.Header.Get("X-Timecode") != testSourceTimecode(uint64(want), 30) {
			t.Fatalf("timecode=%q", part.Header.Get("X-Timecode"))
		}
		if _, err := io.Copy(io.Discard, part); err != nil {
			t.Fatal(err)
		}
		if err := part.Close(); err != nil {
			t.Fatal(err)
		}
	}
	unauthorized, err := http.Get(server.URL + "/telemetry.json")
	if err != nil {
		t.Fatal(err)
	}
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("telemetry without Bearer returned %d", unauthorized.StatusCode)
	}
	telemetryRequest, err := http.NewRequest(http.MethodGet, server.URL+"/telemetry.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	telemetryRequest.Header.Set("Authorization", "Bearer test-token")
	telemetry, err := http.DefaultClient.Do(telemetryRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer telemetry.Body.Close()
	var summary map[string]any
	if err := json.NewDecoder(telemetry.Body).Decode(&summary); err != nil {
		t.Fatal(err)
	}
	if telemetry.StatusCode != http.StatusOK || summary["mode"] != "motion" || summary["started_at"] == "" || summary["frames"].(float64) < 2 {
		t.Fatalf("unexpected telemetry: %+v", summary)
	}
}

func TestTestSourceCalibrationGradientAndTimecode(t *testing.T) {
	calibration, err := testSourceJPEG(testSourceConfig{Width: 140, Height: 70, Mode: "calibration"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	decoded, _, err := image.Decode(bytes.NewReader(calibration))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.At(10, 10) == decoded.At(130, 10) || decoded.At(5, 65) == decoded.At(135, 65) {
		t.Fatal("calibration image did not contain color and grayscale references")
	}
	gradient, err := testSourceJPEG(testSourceConfig{Width: 80, Height: 60, Mode: "gradient"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	decoded, _, err = image.Decode(bytes.NewReader(gradient))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.At(2, 2) == decoded.At(77, 57) {
		t.Fatal("gradient endpoints were identical")
	}
	const fps = 25
	if got := testSourceTimecode(uint64(3661*fps+7), fps); got != "01:01:01:07" {
		t.Fatalf("timecode=%s", got)
	}
	if testSourceTimecode(uint64(25*24*60*60*fps), fps) != "00:00:00:00" {
		t.Fatal("timecode did not wrap at one day")
	}
}

func TestTestSourceVideoLoopUnderBoundedBudget(t *testing.T) {
	if !assets.Enabled {
		t.Skip("video loops are only available in the Standard edition")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is unavailable")
	}
	if ffprobe, err := exec.LookPath("ffprobe"); err != nil || ffprobe == "" {
		t.Skip("ffprobe is unavailable")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "sample.mp4")
	command := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=8:duration=1", "-an", "-threads", "1", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+faststart", "-y", video)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create deterministic local video: %v (%d bytes)", err, len(output))
	}
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	frames, err := loadTestSourceVideo("sample.mp4", 128, 72, 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) < 2 || len(frames) > testSourceMaxFrames {
		t.Fatalf("decoded %d frames", len(frames))
	}
	total := 0
	for _, frame := range frames {
		total += len(frame)
		decoded, _, err := image.Decode(bytes.NewReader(frame))
		if err != nil || decoded.Bounds().Dx() != 128 || decoded.Bounds().Dy() != 72 {
			t.Fatalf("invalid normalized frame: %v", err)
		}
	}
	if total > testSourceMaxTotalBytes {
		t.Fatalf("decoded video retained %d bytes", total)
	}
	if bytes.Equal(frames[0], frames[len(frames)-1]) {
		t.Fatal("video loop did not preserve changing frames")
	}
}

func TestLoadTestSourceFramesRejectsTooManyAndMalformedInputs(t *testing.T) {
	tooMany := t.TempDir()
	for i := 0; i <= testSourceMaxFrames; i++ {
		name := filepath.Join(tooMany, fmt.Sprintf("%03d.png", i))
		if err := os.WriteFile(name, []byte("not decoded because the count is rejected first"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loadTestSourceFrames(tooMany, 64, 64); err == nil {
		t.Fatal("expected a frame count limit error")
	}
	malformed := t.TempDir()
	if err := os.WriteFile(filepath.Join(malformed, "bad.jpg"), []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTestSourceFrames(malformed, 64, 64); err == nil {
		t.Fatal("expected a malformed image error")
	}
}
