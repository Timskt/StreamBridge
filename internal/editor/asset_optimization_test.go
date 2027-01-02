//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/virtualsource"
)

func optimizationFixture(t *testing.T, dir, name, src, duration string) {
	t.Helper()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("local %s unavailable", name)
		}
		t.Setenv("STREAMBRIDGE_"+strings.ToUpper(name), path)
	}
	cmd := exec.Command("ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", src,
		"-t", duration, "-an", "-c:v", "libx264", "-threads", "1", "-bf", "2", "-pix_fmt", "yuv420p", "-y", filepath.Join(dir, name))
	if err := cmd.Run(); err != nil {
		t.Skipf("local ffmpeg cannot create an H.264 fixture: %v", err)
	}
}

const optimizationPath = "/api/assets/optimize"
const optimizationCommand = `{"file":"source.mp4","preset":"eco"}`

func removeOptimizationIndex(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, ".streambridge-optimized.json")); err != nil {
		t.Fatal(err)
	}
}

func TestAssetOptimizationRoundTripAndConflict(t *testing.T) {
	s := testEditor(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	optimizationFixture(t, dir, "source.mp4", "testsrc2=size=96x64:rate=15", "1.4")
	type response struct {
		Asset        assets.Metadata  `json:"asset"`
		Plan         optimizationPlan `json:"optimization"`
		CopyVerified bool             `json:"copy_verified"`
		Reused       bool             `json:"reused"`
	}
	post := func(path, body string, status int) response {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, assetRequest(s, path, http.MethodPost, []byte(body)))
		if bytes.Contains(w.Body.Bytes(), []byte(dir)) || bytes.Contains(w.Body.Bytes(), []byte(s.Code())) {
			t.Fatal("optimization leaked a private path or log-in code")
		}
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d, response %s", path, w.Code, status, w.Body.Bytes())
		}
		var result response
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	plan := post("/api/assets/probe", `{"file":"source.mp4","optimize":true}`, http.StatusOK).Plan
	if plan.CopyCandidate || len(plan.Presets) != 3 || plan.Presets[0].FPS != 12 || plan.Presets[2].VideoCodec != "h265" || !strings.Contains(plan.Reason, "B 帧") {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	created := post(optimizationPath, optimizationCommand, http.StatusCreated)
	if !created.CopyVerified || created.Reused || !strings.HasPrefix(created.Asset.File, "live-v1-eco-") || len(created.Asset.Audio) != 0 ||
		created.Asset.FPS != 12 || created.Asset.Width != 96 || created.Asset.Height != 64 || created.Asset.HasBFrames != 0 {
		t.Fatalf("unexpected result: %+v", created)
	}
	if reused := post(optimizationPath, optimizationCommand, http.StatusOK); reused.Asset.File != created.Asset.File || !reused.Reused {
		t.Fatal("existing derivative was not reused")
	}
	removeOptimizationIndex(t, dir)
	if reused := post(optimizationPath, optimizationCommand, http.StatusOK); reused.Asset.File != created.Asset.File || !reused.Reused {
		t.Fatal("existing derivative was not validated and registered after losing the index")
	}
	optimizationFixture(t, dir, "other.mp4", "color=blue:size=96x64:rate=15", "1.4")
	other := post(optimizationPath, `{"file":"other.mp4","preset":"eco"}`, http.StatusCreated).Asset.File
	if other == created.Asset.File {
		t.Fatal("different source contents collide")
	}
	forged, err := os.ReadFile(filepath.Join(dir, other))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, created.Asset.File), forged, 0600); err != nil {
		t.Fatal(err)
	}
	post(optimizationPath, optimizationCommand, http.StatusConflict)
	if current, err := os.ReadFile(filepath.Join(dir, created.Asset.File)); err != nil || !bytes.Equal(current, forged) {
		t.Fatal("a conflicting existing file was overwritten")
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.mp4"), []byte("broken mp4"), 0600); err != nil {
		t.Fatal(err)
	}
	post(optimizationPath, `{"file":"broken.mp4","preset":"eco"}`, http.StatusUnprocessableEntity)
	for i := 0; i < assets.MaxEntries; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.txt", i)), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	post(optimizationPath, `{"file":"source.mp4","preset":"balanced"}`, http.StatusInsufficientStorage)
}

func TestAssetOptimizationCodecsAndAudio(t *testing.T) {
	s := testEditor(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	optimizationFixture(t, dir, "silent.mp4", "testsrc2=size=96x64:rate=15", "0.9")
	if err := exec.Command("ffmpeg", "-v", "error", "-i", filepath.Join(dir, "silent.mp4"), "-f", "lavfi", "-i", "sine=f=500:r=22050:d=0.4",
		"-c:v", "copy", "-c:a", "aac", filepath.Join(dir, "source.mp4")).Run(); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(dir, "source.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "renamed.mp4"), source, 0600); err != nil {
		t.Fatal(err)
	}
	post := func(file, preset, audio string, want int) assets.Metadata {
		t.Helper()
		body := fmt.Appendf(nil, `{"file":%q,"preset":%q,"audio":%q}`, file, preset, audio)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, assetRequest(s, optimizationPath, http.MethodPost, body))
		if w.Code != want {
			t.Fatalf("%s/%s/%s returned %d, want %d: %s", file, preset, audio, w.Code, want, w.Body.Bytes())
		}
		var response struct {
			Asset assets.Metadata `json:"asset"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Asset
	}
	post("silent.mp4", "eco", "g711a", http.StatusUnprocessableEntity)
	for _, tc := range []struct{ preset, audio, videoCodec, audioCodec string }{
		{"eco", "g711a", "h264", "pcm_alaw"},
		{"low_bandwidth", "mute", "hevc", ""},
		{"low_bandwidth", "g711a", "hevc", "pcm_alaw"},
		{"low_bandwidth", "g711u", "hevc", "pcm_mulaw"},
	} {
		t.Run(tc.preset+"/"+tc.audio, func(t *testing.T) {
			if tc.videoCodec == "hevc" && virtualsource.CheckHEVC() != nil {
				t.Skip("local FFmpeg lacks libx265")
			}
			item := post("source.mp4", tc.preset, tc.audio, http.StatusCreated)
			if item.Width != 96 || item.Height != 64 || item.FPS != 12 || item.VideoCodec != tc.videoCodec || item.HasBFrames != 0 ||
				!strings.HasPrefix(item.File, "live-v2-"+tc.preset+"-"+tc.audio+"-") || filepath.Ext(item.File) != ".mkv" {
				t.Fatalf("unexpected derivative: %+v", item)
			}
			if tc.audioCodec == "" && len(item.Audio) != 0 || tc.audioCodec != "" &&
				(len(item.Audio) != 1 || item.Audio[0].Codec != tc.audioCodec || item.Audio[0].SampleRate != 8000 || item.Audio[0].Channels != 1) {
				t.Fatalf("unexpected derivative audio: %+v", item.Audio)
			}
			if other := post("renamed.mp4", tc.preset, tc.audio, http.StatusOK); other.File != item.File {
				t.Fatalf("identical file was regenerated: %s", other.File)
			}
			removeOptimizationIndex(t, dir)
			if other := post("renamed.mp4", tc.preset, tc.audio, http.StatusOK); other.File != item.File {
				t.Fatalf("cold index reused wrong file: %s", other.File)
			}
			if err := os.WriteFile(filepath.Join(dir, item.File), source, 0600); err != nil {
				t.Fatal(err)
			}
			post("source.mp4", tc.preset, tc.audio, http.StatusConflict)
		})
	}
}

func TestAssetOptimizationProtection(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	const valid = optimizationCommand
	for _, tc := range []struct {
		name, method, origin, contentType, body, code string
		status                                        int
	}{
		{"anonymous", http.MethodPost, s.Address(), "application/json", valid, "", http.StatusUnauthorized},
		{"read-only", http.MethodPost, s.Address(), "application/json", valid, s.readOnlyCode, http.StatusForbidden},
		{"cross-origin", http.MethodPost, "https://other.example", "application/json", valid, s.Code(), http.StatusForbidden},
		{"wrong type", http.MethodPost, s.Address(), "application/octet-stream", valid, s.Code(), http.StatusForbidden},
		{"wrong method", http.MethodGet, s.Address(), "application/json", valid, s.Code(), http.StatusMethodNotAllowed},
		{"unsupported preset", http.MethodPost, s.Address(), "application/json", `{"file":"x.mp4","preset":"high"}`, s.Code(), http.StatusBadRequest},
		{"extra field", http.MethodPost, s.Address(), "application/json", `{"file":"x.mp4","preset":"eco","extra":true}`, s.Code(), http.StatusBadRequest},
		{"extra document", http.MethodPost, s.Address(), "application/json", valid + "{}", s.Code(), http.StatusBadRequest},
		{"large body", http.MethodPost, s.Address(), "application/json", strings.Repeat(" ", 1025) + valid, s.Code(), http.StatusBadRequest},
		{"outside catalog", http.MethodPost, s.Address(), "application/json", `{"file":"../source.mp4","preset":"eco"}`, s.Code(), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := assetRequest(s, optimizationPath, tc.method, []byte(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			r.Header.Set("Origin", tc.origin)
			if tc.code == "" {
				r.Header.Del("Authorization")
			} else {
				r.Header.Set("Authorization", "Bearer "+tc.code)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d, want %d", w.Code, tc.status)
			}
		})
	}
}

func TestAssetOptimizationCancelAndSingleSlot(t *testing.T) {
	s := testEditor(t)
	dir := t.TempDir()
	work := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, work)
	}
	optimizationFixture(t, dir, "source.mp4", "color=green:size=960x540:rate=25", "12")
	request := func() *http.Request {
		return assetRequest(s, optimizationPath, http.MethodPost, []byte(optimizationCommand))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, request().WithContext(ctx))
		done <- w.Code
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if matches, _ := filepath.Glob(filepath.Join(work, "streambridge-optimize-*", "output.mp4")); len(matches) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background encoder did not launch")
		}
		select {
		case status := <-done:
			t.Fatalf("background encoder returned early: %d", status)
		case <-time.After(5 * time.Millisecond):
		}
	}
	busy := httptest.NewRecorder()
	s.ServeHTTP(busy, request())
	if busy.Code != http.StatusTooManyRequests || busy.Header().Get("Retry-After") == "" {
		t.Fatalf("concurrent optimization returned %d", busy.Code)
	}
	cancel()
	select {
	case status := <-done:
		if status != http.StatusRequestTimeout {
			t.Fatalf("canceled optimization returned %d", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not stop FFmpeg")
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatal("cancellation left staged files")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "source.mp4" {
		t.Fatal("cancellation published a derivative or changed the source")
	}
	created := httptest.NewRecorder()
	s.ServeHTTP(created, request())
	if created.Code != http.StatusCreated {
		t.Fatalf("the canceled worker did not release its slot: %d %s", created.Code, created.Body.Bytes())
	}
}
