//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/assets"
)

const storyboardPath = "/api/assets/storyboard"

func TestAssetStoryboardAuthorizationAndAdmission(t *testing.T) {
	const readerCode = "reader-test-storyboard"
	s, err := ListenWithCodesAt(filepath.Join(t.TempDir(), "gateway.yaml"), "127.0.0.1:0", "editor-test-storyboard", readerCode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	if err := os.WriteFile(filepath.Join(dir, "status.txt"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "over.mp4")
	file, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(assets.MaxVideoBytes + 1); err != nil {
		file.Close()
		t.Skipf("filesystem cannot truncate a temporary file: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "nonfile.png"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body, method string
		set                func(*http.Request)
		want               int
	}{
		{"anonymous", "{}", "POST", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"read-only", "{}", "POST", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+readerCode) }, 403},
		{"wrong method", "{}", "GET", nil, 405},
		{"cross-site", "{}", "POST", func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") }, 403},
		{"wrong MIME", "{}", "POST", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 403},
		{"unknown field", "{\"file\":\"clip.mp4\",\"url\":\"unknown\"}", "POST", nil, 400},
		{"extra value", "{\"file\":\"clip.mp4\"} {}", "POST", nil, 400},
		{"oversize body", fmt.Sprintf("{\"file\":%q}", strings.Repeat("x", 1024)), "POST", nil, 400},
		{"oversize file", "{\"file\":\"over.mp4\"}", "POST", nil, 422},
		{"non-media", "{\"file\":\"status.txt\"}", "POST", nil, 422},
		{"outside path", "{\"file\":\"../clip.mp4\"}", "POST", nil, 400},
		{"directory", "{\"file\":\"nonfile.png\"}", "POST", nil, 422},
		{"ambiguous action", "{\"file\":\"clip.mp4\",\"action\":\"clear\"}", "POST", nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := assetRequest(s, storyboardPath, tc.method, []byte(tc.body))
			if tc.set != nil {
				tc.set(r)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.want || bytes.Contains(w.Body.Bytes(), []byte(dir)) {
				t.Fatalf("got %d want %d", w.Code, tc.want)
			}
		})
	}
	if os.Symlink(big, filepath.Join(dir, "alias.mp4")) == nil {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, assetRequest(s, storyboardPath, "POST", []byte("{\"file\":\"alias.mp4\"}")))
		if w.Code != 422 {
			t.Fatalf("symlink returned %d", w.Code)
		}
	}
	storyboardSlot.Lock()
	defer storyboardSlot.Unlock()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, assetRequest(s, storyboardPath, "POST", []byte("{\"file\":\"clip.mp4\"}")))
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("concurrent request returned %d", w.Code)
	}
}

func TestAssetStoryboardReuseClearAndCancellation(t *testing.T) {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("local FFmpeg is unavailable")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", path)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	s := testEditor(t)
	// PNG NoCompression keeps both different images the same byte length.
	makePNG := func(red uint8) []byte {
		picture := image.NewNRGBA(image.Rect(0, 0, 40, 20))
		for y := range 20 {
			for x := range 40 {
				picture.SetNRGBA(x, y, color.NRGBA{R: red, B: 255 - red, A: 255})
			}
		}
		var data bytes.Buffer
		encoder := png.Encoder{CompressionLevel: png.NoCompression}
		if err := encoder.Encode(&data, picture); err != nil {
			t.Fatal(err)
		}
		return data.Bytes()
	}
	oldBytes, newBytes := makePNG(12), makePNG(244)
	if len(oldBytes) != len(newBytes) {
		t.Fatal("fixture unexpectedly changed size")
	}
	name := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(name, oldBytes, 0600); err != nil {
		t.Fatal(err)
	}
	type response struct {
		Storyboard assets.Storyboard
		Reused     bool
		Cleared    bool
	}
	post := func(body string, want int) response {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, assetRequest(s, storyboardPath, "POST", []byte(body)))
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() > assetStoryboardMaxReply ||
			bytes.Contains(w.Body.Bytes(), []byte(dir)) || bytes.Contains(w.Body.Bytes(), []byte(s.Code())) {
			t.Fatalf("status %d want %d, unsafe headers or body size %d", w.Code, want, w.Body.Len())
		}
		var result response
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := post("{\"file\":\"shot.png\"}", 200)
	if first.Reused || first.Storyboard.Kind != "image" || len(first.Storyboard.Frames) != 1 {
		t.Fatal("miss did not generate a picture")
	}
	newName := filepath.Join(dir, "renamed.png")
	if err := os.Rename(name, newName); err != nil {
		t.Fatal(err)
	}
	const renamed = "{\"file\":\"renamed.png\"}"
	t.Setenv("STREAMBRIDGE_FFMPEG", filepath.Join(dir, "missing-ffmpeg"))
	cached := post(renamed, 200)
	if !cached.Reused || !bytes.Equal(first.Storyboard.Frames[0].JPEG, cached.Storyboard.Frames[0].JPEG) {
		t.Fatal("unchanged asset not reused after rename")
	}
	before, err := os.Stat(newName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newName, newBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newName, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	post(renamed, 503)
	t.Setenv("STREAMBRIDGE_FFMPEG", path)
	changed := post(renamed, 200)
	if changed.Reused || len(changed.Storyboard.Frames) != 1 || bytes.Equal(first.Storyboard.Frames[0].JPEG, changed.Storyboard.Frames[0].JPEG) {
		t.Fatal("in-place same size and mtime incorrectly reused")
	}
	if !post("{\"action\":\"clear\"}", 200).Cleared {
		t.Fatal("clear was not acknowledged")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", filepath.Join(dir, "missing-ffmpeg"))
	post(renamed, 503)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, assetRequest(s, storyboardPath, "POST", []byte(renamed)).WithContext(ctx))
	if w.Code != 408 {
		t.Fatalf("canceled request returned %d", w.Code)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("storyboard persisted files in the catalog")
	}
}

func TestAssetStoryboardCancelsActiveWorkerAndRejectsExcessOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process fixture uses a Unix shell")
	}
	s := testEditor(t)
	assetsDir, work := t.TempDir(), t.TempDir()
	writeAssetTestImage(t, filepath.Join(assetsDir, "poster.png"))
	t.Setenv("STREAMBRIDGE_ASSETS", assetsDir)
	t.Setenv("TMPDIR", work)
	executable := filepath.Join(t.TempDir(), "test-decoder")
	t.Setenv("STREAMBRIDGE_FFMPEG", executable)
	useScript := func(body string) {
		t.Helper()
		if err := os.WriteFile(executable, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	useScript(": > started\nexec sleep 20\n")
	post := func(ctx context.Context) int {
		r := assetRequest(s, storyboardPath, "POST", []byte(`{"file":"poster.png"}`))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r.WithContext(ctx))
		return w.Code
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- post(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if markers, _ := filepath.Glob(filepath.Join(work, "streambridge-storyboard-*", "started")); len(markers) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("decoder fixture did not start")
		}
		select {
		case status := <-done:
			t.Fatalf("decoder exited before cancellation: %d", status)
		case <-time.After(5 * time.Millisecond):
		}
	}
	busy := post(t.Context())
	start := time.Now()
	cancel()
	select {
	case status := <-done:
		if busy != http.StatusTooManyRequests || status != http.StatusRequestTimeout {
			t.Fatalf("concurrent request %d, canceled request %d", busy, status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation left a decoder running")
	}
	t.Logf("active decoder cancellation and slot release: %v", time.Since(start))
	// A decoder that keeps writing after its one frame must be stopped
	// before it fills the pipe. The job must reuse the just released slot.
	useScript("exec cat /dev/zero\n")
	if status := post(t.Context()); status != http.StatusUnprocessableEntity {
		t.Fatalf("unbounded decoder output returned %d", status)
	}
	if files, err := os.ReadDir(work); err != nil || len(files) != 0 || s.storyboards.bytes != 0 {
		t.Fatal("failed jobs retained files or cache entries")
	}
}

func TestAssetStoryboardCacheLimitAndIdleExpiry(t *testing.T) {
	dir := t.TempDir()
	catalog, err := assets.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { catalog.Close() })
	cache := new(assetStoryboardCache)
	t.Cleanup(func() { cache.clear(true) })
	var keys []assets.StoryboardKey
	for i := range assetStoryboardEntries + 2 {
		if err := os.WriteFile(filepath.Join(dir, "same.png"), []byte(fmt.Sprintf("fixture-%d", i)), 0600); err != nil {
			t.Fatal(err)
		}
		key, _, err := catalog.StoryboardFingerprint(t.Context(), "same.png")
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	now := time.Now()
	for _, key := range keys[:assetStoryboardEntries] {
		cache.put(key, []byte("{}"), now)
	}
	if cache.lookup(keys[0], now) == nil {
		t.Fatal("first key missing before access")
	}
	cache.put(keys[assetStoryboardEntries], []byte("{}"), now)
	if cache.lookup(keys[1], now) != nil || cache.lookup(keys[0], now) == nil {
		t.Fatal("entry LRU failed")
	}
	for _, key := range keys {
		cache.put(key, make([]byte, assetStoryboardMaxReply), now)
	}
	if cache.bytes > assetStoryboardBytes || len(cache.entries) != 2 {
		t.Fatal("byte limit not enforced")
	}
	cache.clear(false)
	cache.put(keys[0], []byte("{}"), time.Now().Add(-assetStoryboardTTL+15*time.Millisecond))
	deadline := time.Now().Add(time.Second)
	for {
		cache.mu.Lock()
		expired := cache.bytes == 0 && cache.timer == nil && len(cache.entries) == 0
		cache.mu.Unlock()
		if expired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cache did not expire while idle")
		}
		time.Sleep(time.Millisecond)
	}
	cache.clear(true)
	cache.put(keys[0], []byte("{}"), now)
	if cache.bytes != 0 || cache.timer != nil {
		t.Fatal("closed cache retained work")
	}
}
