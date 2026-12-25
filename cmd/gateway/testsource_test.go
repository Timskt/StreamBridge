package main

import (
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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
