//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/recording"
)

func TestScopedMediaArchiveAgainstLocalGateway(t *testing.T) {
	browser := os.Getenv("STREAMBRIDGE_MEDIA_ARCHIVE_BROWSER") == "1"
	if !browser && os.Getenv("STREAMBRIDGE_MEDIA_ARCHIVE") != "1" {
		t.Skip("enable STREAMBRIDGE_MEDIA_ARCHIVE=1 or STREAMBRIDGE_MEDIA_ARCHIVE_BROWSER=1 for local media integration")
	}
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	frames, format := directorH264Fixture(t)
	cameraURL, camera := startDirectorCamera(t, format, frames)
	archive := t.TempDir()
	cfg := config.Config{
		RTSPListen: fmt.Sprintf("127.0.0.1:%d", loopbackPort(t)), LogLevel: "error",
		Filters: []config.Filter{{ID: "fixed-gop", GOP: 10}},
		Sources: []config.Source{{
			ID: "camera", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			History:     config.HistoryConfig{Enabled: true, Seconds: 30, MaxMiB: 8, MaxFrames: 500},
			Recording:   config.RecordingConfig{Directory: archive, LoopSegmentSeconds: 2, MaxMiB: 32, MaxFiles: 32},
			RTSPOutputs: []config.RTSPOutput{{Path: "source", Username: "fixture", Password: rand.Text()}},
			VirtualChannels: []config.VirtualChannel{{
				ID: "door", X: 80, Y: 40, Width: 160, Height: 100, Filter: "fixed-gop",
				Recording: config.RecordingConfig{Directory: archive, LoopSegmentSeconds: 2, MaxMiB: 32, MaxFiles: 32},
			}},
		}},
	}
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	web, err := ListenWithCodeAt(path, "0.0.0.0:0", rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = web.Close() })
	operator, historyCode, recordingCode := rand.Text(), rand.Text(), rand.Text()
	web.readOnlyCode = operator
	accounts, _ := json.Marshal([]monitorAccount{
		{ID: "archives", Code: recordingCode, Role: "viewer", RecordingRead: []string{"camera#door"}},
		{ID: "history", Code: historyCode, Role: "viewer", HistoryRead: []string{"camera"}},
	})
	if err := web.ConfigureAccounts(string(accounts)); err != nil {
		t.Fatal(err)
	}
	local := web.Address()
	if browser && strings.Contains(local, "127.0.0.1") {
		t.Skip("an available local non-loopback IPv4 interface is required for the LAN browser test")
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	ready := make(chan struct{})
	var historyReads atomic.Int32
	go func() {
		done <- app.RunWithOptions(ctx, parsed, "scoped-media-archives", app.Options{Serve: func(ctx context.Context, g *app.Gateway) error {
			web.gateway, web.snapshot = g, g.Monitor.Current
			server := &http.Server{ReadHeaderTimeout: 3 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/source-history/replay" {
					historyReads.Add(1)
					defer historyReads.Add(-1)
				}
				web.ServeHTTP(w, r)
			})}
			failed := make(chan error, 1)
			go func() { failed <- server.Serve(web.listener) }()
			close(ready)
			defer server.Close()
			select {
			case <-ctx.Done():
				return nil
			case err := <-failed:
				return err
			}
		}})
	}()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("archive test gateway did not start")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	fetch := func(method, route, code, byteRange string, expected int) ([]byte, http.Header) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, local+route, nil)
		if err != nil {
			t.Fatal("build archive request")
		}
		if code != "" {
			r.Header.Set("Authorization", "Bearer "+code)
		}
		if byteRange != "" {
			r.Header.Set("Range", byteRange)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatalf("local archive API: %v", err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
		if err != nil || response.StatusCode != expected || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("archive API %s %s: %d, want %d (%v)", method, route, response.StatusCode, expected, err)
		}
		return data, response.Header
	}
	channel := "camera%23door"
	list := recordingFilesPath + "?source=" + channel
	var page recording.CatalogPage
	for deadline := time.Now().Add(14 * time.Second); ; {
		data, _ := fetch("GET", list, recordingCode, "", 200)
		if err := json.Unmarshal(data, &page); err != nil || bytes.Contains(data, []byte(archive)) {
			t.Fatal("invalid or path-disclosing catalog response")
		}
		if len(page.Files) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("virtual recorder did not finalize two moving segments")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The newest file may be a short, correctly closed segment at an input
	// discontinuity. Check a complete steady-state window as well as the
	// listing order, which has its own explicit regression.
	item := page.Files[len(page.Files)-1]
	content := recordingContentPath + "?source=" + channel + "&file=" + url.QueryEscape(item.Name)
	data, header := fetch("GET", content, recordingCode, "", 200)
	if int64(len(data)) != item.Size || !strings.Contains(header.Get("Content-Disposition"), item.Name) {
		t.Fatal("download did not contain the finalized file")
	}
	onDisk, err := os.ReadFile(filepath.Join(archive, "camera#door", item.Name))
	if err != nil || !bytes.Equal(data, onDisk) {
		t.Fatal("download differed from the completed virtual channel PS")
	}
	decodedArchive(t, data, "160x100", 8)
	parts, _ := fetch("GET", content, recordingCode, "bytes=0-31", http.StatusPartialContent)
	if !bytes.Equal(parts, data[:32]) {
		t.Fatal("range download did not match recording")
	}
	fetch("GET", content, recordingCode, "bytes=0-2,5-7", http.StatusRequestedRangeNotSatisfiable)
	fetch("HEAD", content, recordingCode, "", 200)
	fetch("GET", content, "", "", 401)
	fetch("GET", content, historyCode, "", 403)
	fetch("GET", content, operator, "", 403)
	fetch("GET", content+"&source="+channel, recordingCode, "", 403)
	fetch("GET", strings.Replace(content, channel, "camera", 1), recordingCode, "", 403)
	fetch("GET", strings.Replace(content, channel, "camera%23other", 1), recordingCode, "", 403)
	fetch("GET", list+"&before=..", recordingCode, "", 400)
	fetch("GET", list+"&limit=101", recordingCode, "", 400)
	fetch("GET", list+"&file=unused", recordingCode, "", 403)
	fetch("POST", "/api/recording/trigger", recordingCode, "", 403)
	web.recordingReadMu.Lock()
	fetch("GET", content, recordingCode, "", 429)
	web.recordingReadMu.Unlock()
	web.recordingListMu.Lock()
	fetch("GET", list, recordingCode, "", 429)
	web.recordingListMu.Unlock()
	indexed, _ := fetch("GET", list+"&limit=1", recordingCode, "", 200)
	if err := json.Unmarshal(indexed, &page); err != nil || len(page.Files) != 1 || page.NextBefore == "" {
		t.Fatal("first archive page did not expose a bounded cursor")
	}
	history, _ := fetch("GET", "/api/source-history/replay?source=camera", historyCode, "", 200)
	decodedArchive(t, history, "320x180", 8)
	query := sourceHistorySnapshotPath + "?source=camera"
	latest, head := fetch("GET", query+"&offset_seconds=0", historyCode, "", 200)
	when := head.Get("X-StreamBridge-Capture-Unix-Ms")
	pts := head.Get("X-StreamBridge-Video-PTS90k")
	if when == "" || pts == "" || head.Get("Content-Type") != "image/jpeg" {
		t.Fatal("history snapshot did not report the exact image time, PTS and content type")
	}
	full, err := jpeg.DecodeConfig(bytes.NewReader(latest))
	if err != nil || full.Width != 320 || full.Height != 180 {
		t.Fatalf("expected full-size JPEG: %v", err)
	}
	crop, pinned := fetch("GET", query+"&at_unix_ms="+when+"&region=250,250,500,500", historyCode, "", 200)
	region, err := jpeg.DecodeConfig(bytes.NewReader(crop))
	if err != nil || region.Width != 160 || region.Height != 90 || pinned.Get("X-StreamBridge-Capture-Unix-Ms") != when || pinned.Get("X-StreamBridge-Video-PTS90k") != pts {
		t.Fatalf("expected cropped JPEG at the pinned time: %v", err)
	}
	earlier, prior := fetch("GET", query+"&offset_seconds=2", historyCode, "", 200)
	if prior.Get("X-StreamBridge-Capture-Unix-Ms") >= when || bytes.Equal(latest, earlier) {
		t.Fatal("distinct capture times did not yield different frame bytes")
	}
	fetch("GET", query+"&offset_seconds=0", recordingCode, "", 403)
	fetch("GET", query+"&offset_seconds=3600", historyCode, "", 204)
	busy, ok := web.previewSlots.acquire("")
	if !ok {
		t.Fatal("history screenshot left the decoder budget occupied")
	}
	fetch("GET", query+"&offset_seconds=0", historyCode, "", 429)
	busy()
	fetch("GET", query+"&at_unix_ms="+when, operator, "", 200)
	if camera.plays.Load() != 1 {
		t.Fatalf("history and both recorders opened %d RTSP reads", camera.plays.Load())
	}
	if browser {
		processCtx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "media-archive-smoke.cjs"))
		command.Env = append(os.Environ(), "STREAMBRIDGE_ARCHIVE_URL="+local, "STREAMBRIDGE_HISTORY_CODE="+historyCode,
			"STREAMBRIDGE_ARCHIVE_CODE="+recordingCode, "STREAMBRIDGE_ARCHIVE_ITEM="+item.Name,
			fmt.Sprintf("STREAMBRIDGE_ARCHIVE_DIGEST=%x", sha256.Sum256(data)))
		output, err := command.CombinedOutput()
		safe := strings.NewReplacer(web.code, "[redacted]", historyCode, "[redacted]", recordingCode, "[redacted]").Replace(string(output))
		if err != nil {
			t.Fatalf("archive browser check: %v\n%s", err, safe)
		}
		t.Log(strings.TrimSpace(safe))
		for deadline := time.Now().Add(4 * time.Second); historyReads.Load() != 0 || web.previewSlots.snapshot().Active != 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("leaked browser history reader or decoder")
			}
		}
	}
	// A dropped backpressured reader must release the single transfer slot.
	// Use a sparse file so this path does not need a large fixture in RAM.
	largeName := "loop-20260601T000000.000000000Z-000001.ps"
	largePath := filepath.Join(archive, "camera#door", largeName)
	large, err := os.OpenFile(largePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	err = large.Truncate(24 << 20)
	if closeErr := large.Close(); err != nil || closeErr != nil {
		t.Fatal("create sparse cancellation fixture", err, closeErr)
	}
	downloadCtx, cancelDownload := context.WithCancel(t.Context())
	defer cancelDownload()
	largeURL := local + recordingContentPath + "?source=" + channel + "&file=" + largeName
	r, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, largeURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+recordingCode)
	response, err := client.Do(r)
	if err != nil {
		t.Fatal("start sparse cancellation fixture", err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 || response.ContentLength != 24<<20 {
		t.Fatal("sparse response was not opened for streaming")
	}
	fetch("HEAD", content, recordingCode, "", 429)
	cancelDownload()
	_ = response.Body.Close()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if web.recordingReadMu.TryLock() {
			web.recordingReadMu.Unlock()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("aborted download still occupied the recording transfer slot")
		}
	}
	fetch("HEAD", content, recordingCode, "", 200)
	t.Log("24 MiB backpressured HTTP cancellation released the download slot")
	if runtime.GOOS == "linux" {
		t.Run("snapshot cancel during decode", func(t *testing.T) {
			blocked := filepath.Join(t.TempDir(), "ffmpeg-blocked")
			if err := os.WriteFile(blocked, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STREAMBRIDGE_FFMPEG", blocked)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, local+query+"&offset_seconds=0", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+historyCode)
			result := make(chan error, 1)
			go func() {
				response, err := client.Do(req)
				if response != nil {
					_ = response.Body.Close()
				}
				result <- err
			}()
			var pid int
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && pid == 0; time.Sleep(10 * time.Millisecond) {
				web.previewSlots.mu.Lock()
				for child := range web.previewSlots.decoders {
					pid = child
				}
				web.previewSlots.mu.Unlock()
			}
			if pid == 0 {
				t.Fatal("history screenshot did not start the test decoder")
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled request returned %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("HTTP cancellation did not return")
			}
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if web.replayMu.TryLock() {
					web.replayMu.Unlock()
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("canceled decoder did not release the history slot")
				}
			}
			if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !errors.Is(err, os.ErrNotExist) || web.previewSlots.snapshot().Active != 0 {
				t.Fatalf("canceled decoder was not reaped: %v", err)
			}
		})
		fetch("GET", query+"&offset_seconds=0", historyCode, "", 200)
	}
	t.Log("decoded full virtual-channel segment and original history; both recorders and playback shared one fake RTSP pull")
}

func decodedArchive(t *testing.T, data []byte, dimension string, atLeast int) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "mpeg", "-i", "pipe:0", "-an", "-threads", "1", "-f", "framemd5", "pipe:1")
	command.Stdin = bytes.NewReader(data)
	output, err := command.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("#dimensions 0: "+dimension)) {
		t.Fatalf("archive did not decode as %s: %v", dimension, err)
	}
	unique := map[string]bool{}
	frames := 0
	for _, line := range strings.Split(string(output), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if index := strings.LastIndexByte(line, ','); index >= 0 {
			frames++
			unique[strings.TrimSpace(line[index+1:])] = true
		}
	}
	if frames < atLeast || len(unique) < atLeast {
		t.Fatalf("archive lacked changing frames: frames=%d unique=%d", frames, len(unique))
	}
	t.Logf("%s PS playback decoded %d frames, %d different", dimension, frames, len(unique))
}
