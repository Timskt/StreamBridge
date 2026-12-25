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
	"path/filepath"
	"testing"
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
