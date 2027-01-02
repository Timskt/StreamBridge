//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

const cleanupPath = "/api/assets/optimize/cleanup"
const inspectCleanupBody = `{"action":"inspect"}`

type cleanupPreview struct {
	cleanupItem
	Revision string
	Proof    string
}

func cleanupPost(t *testing.T, s *Server, body string, code int, response any) {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, assetRequest(s, cleanupPath, http.MethodPost, []byte(body)))
	if w.Code != code {
		t.Fatalf("cleanup status = %d, want %d", w.Code, code)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(s.Code())) || bytes.Contains(w.Body.Bytes(), []byte(s.path)) || bytes.Contains(w.Body.Bytes(), []byte(os.Getenv("STREAMBRIDGE_ASSETS"))) {
		t.Fatal("cleanup returned a private path or login code")
	}
	if response != nil {
		if err := json.Unmarshal(w.Body.Bytes(), response); err != nil {
			t.Fatal("invalid cleanup response", err)
		}
	}
}

func createCleanupCopy(t *testing.T, s *Server) assets.Metadata {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, assetRequest(s, optimizationPath, http.MethodPost, []byte(optimizationCommand)))
	if w.Code != http.StatusCreated {
		t.Fatalf("optimization status = %d", w.Code)
	}
	var created struct{ Asset assets.Metadata }
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Asset.SizeBytes < 1 {
		t.Fatal("missing optimized copy")
	}
	return created.Asset
}

func previewCleanup(t *testing.T, s *Server, file string) cleanupPreview {
	t.Helper()
	var result cleanupPreview
	cleanupPost(t, s, fmt.Sprintf(`{"action":"preview","file":%q}`, file), http.StatusOK, &result)
	return result
}

func (p cleanupPreview) deleteBody() string {
	return fmt.Sprintf(`{"action":"delete","file":%q,"revision":%q,"proof":%q}`, p.File, p.Revision, p.Proof)
}

func TestAssetOptimizationCleanupProtectedLifecycle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	const source = "source.mp4"
	optimizationFixture(t, dir, source, "testsrc2=size=96x64:rate=15", "1.1")
	s := testEditor(t)
	created := createCleanupCopy(t, s)
	copyFile := created.File
	copyPath := filepath.Join(dir, copyFile)
	copySize := created.SizeBytes
	forgedName := "live-v1-eco-" + strings.Repeat("0", 32) + ".mp4"
	if err := os.WriteFile(filepath.Join(dir, forgedName), []byte("unregistered"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFPROBE", filepath.Join(dir, "absent-ffprobe"))
	s = testEditor(t) // A new editor has no in-memory optimization state.
	s.readOnlyCode = rand.Text()
	preview := func(file string, code int) cleanupPreview {
		t.Helper()
		var result cleanupPreview
		cleanupPost(t, s, fmt.Sprintf(`{"action":"preview","file":%q}`, file), code, &result)
		return result
	}
	remove := func(plan cleanupPreview, code int) {
		t.Helper()
		var result struct {
			Deleted bool
			Bytes   int64
		}
		cleanupPost(t, s, plan.deleteBody(), code, &result)
		if code == http.StatusOK && (!result.Deleted || result.Bytes != copySize) {
			t.Fatal("cleanup returned incorrect reclaimed bytes")
		}
	}
	var bill cleanupBill
	cleanupPost(t, s, inspectCleanupBody, http.StatusOK, &bill)
	if !bill.Usage.Complete || bill.Usage.Entries != 3 || bill.Unverified.Entries != 1 || bill.Candidates != (cleanupTotals{1, copySize}) || bill.Other.Entries != 1 ||
		bill.Usage.Bytes != bill.Unverified.Bytes+bill.Candidates.Bytes+bill.Other.Bytes {
		t.Fatalf("incorrect directory accounting: %+v", bill)
	}
	preview(forgedName, http.StatusConflict)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, assetRequest(s, "/api/assets/delete?file="+copyFile, http.MethodPost, nil))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "verified_cleanup_required") {
		t.Fatal("ordinary deletion bypassed cleanup safeguards")
	}
	plan := preview(copyFile, http.StatusOK)
	if plan.Status != "verified" || plan.Revision == "" || plan.Proof == "" {
		t.Fatal("preview did not verify the copy")
	}
	if _, err := os.Stat(copyPath); err != nil {
		t.Fatal("preview removed the file", err)
	}
	bad := plan
	bad.Proof = plan.Proof + "0"
	remove(bad, http.StatusConflict)
	bad.Proof = strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10) + "." + strings.Repeat("0", 64)
	remove(bad, http.StatusConflict)
	body, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(body)
	changed[len(changed)/2] ^= 0xff
	if err := os.WriteFile(copyPath, changed, 0600); err != nil {
		t.Fatal(err)
	}
	preview(copyFile, http.StatusConflict)
	remove(plan, http.StatusConflict)
	if err := os.WriteFile(copyPath, body, 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("symlink replacement", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target.mp4")
		if err := os.WriteFile(target, body, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(copyPath); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Remove(copyPath)
			if err := os.WriteFile(copyPath, body, 0600); err != nil {
				t.Error(err)
			}
		})
		if err := os.Symlink(target, copyPath); err != nil {
			t.Skip("creating symbolic links requires filesystem and OS support")
		}
		cleanupPost(t, s, fmt.Sprintf(`{"action":"preview","file":%q}`, copyFile), http.StatusUnprocessableEntity, nil)
		got, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatal("cleanup affected the symlink target")
		}
	})
	plan = preview(copyFile, http.StatusOK)
	current := config.Config{LogLevel: "info"}
	write := func(cfg config.Config) {
		t.Helper()
		if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(current)
	remove(plan, http.StatusConflict)
	plan = preview(copyFile, http.StatusOK)
	withReference := current
	withReference.Filters = []config.Filter{{ID: "fixture", Layers: []config.FilterLayer{{Type: "video", File: copyFile}}}}
	write(withReference)
	if result := preview(copyFile, http.StatusOK); result.Status != "protected" || !slices.Contains(result.Protection, "saved") {
		t.Fatal("saved media reference did not protect its copy")
	}
	withVersion := current
	withVersion.AssetVersions = []config.AssetFamily{{ID: "asset-" + strings.Repeat("0", 32), Current: testAssetVersion(source, 'a'), Previous: []config.AssetVersion{testAssetVersion(copyFile, 'b')}}}
	write(withVersion)
	if result := preview(copyFile, http.StatusOK); result.Status != "protected" || !slices.Contains(result.Protection, "version") {
		t.Fatal("a retained asset version did not protect its copy")
	}
	write(current)
	s.remember("rollback", historyYAML(t, withReference))
	remove(plan, http.StatusConflict) // The disk revision still matches.
	if result := preview(copyFile, http.StatusOK); result.Status != "protected" || !slices.Contains(result.Protection, "history") {
		t.Fatal("rollback history did not protect its copy")
	}
	for i := range 8 {
		s.remember(strconv.Itoa(i), historyYAML(t, current))
	}
	plan = preview(copyFile, http.StatusOK)
	remove(plan, http.StatusOK)
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatal("confirmed cleanup did not remove the optimized copy")
	}
	for _, file := range []string{source, forgedName} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatal("cleanup affected an unrelated file", err)
		}
	}
	var after cleanupBill
	cleanupPost(t, s, inspectCleanupBody, http.StatusOK, &after)
	if after.Usage.Entries != 2 || after.Usage.Bytes != bill.Usage.Bytes-copySize || after.Candidates.Entries != 0 {
		t.Fatalf("incorrect accounting after cleanup: %+v", after)
	}
}

func TestAssetOptimizationCleanupRequestProtection(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	for _, tc := range []struct {
		name, method, origin, contentType, body, code string
		status                                        int
	}{
		{"anonymous", http.MethodPost, s.Address(), "application/json", inspectCleanupBody, "", http.StatusUnauthorized},
		{"read-only", http.MethodPost, s.Address(), "application/json", inspectCleanupBody, s.readOnlyCode, http.StatusForbidden},
		{"cross-origin", http.MethodPost, "https://other.example", "application/json", inspectCleanupBody, s.Code(), http.StatusForbidden},
		{"wrong type", http.MethodPost, s.Address(), "text/plain", inspectCleanupBody, s.Code(), http.StatusForbidden},
		{"wrong method", http.MethodGet, s.Address(), "application/json", inspectCleanupBody, s.Code(), http.StatusMethodNotAllowed},
		{"extra field", http.MethodPost, s.Address(), "application/json", `{"action":"inspect","extra":true}`, s.Code(), http.StatusBadRequest},
		{"outside catalog", http.MethodPost, s.Address(), "application/json", `{"action":"preview","file":"../source.mp4"}`, s.Code(), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := assetRequest(s, cleanupPath, tc.method, []byte(tc.body))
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

func TestAssetOptimizationCleanupReplacementRace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	optimizationFixture(t, dir, "source.mp4", "testsrc2=size=96x64:rate=15", "1.1")
	copy := createCleanupCopy(t, testEditor(t))
	path := filepath.Join(dir, copy.File)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`rtsp_listen: 127.0.0.1:8554
sources:
  - id: camera
    url: rtsp://127.0.0.1:9/synthetic
    rtsp_outputs: [{path: test, filter: main, username: fixture, password: fixture}]
filters:
  - id: main
    director_scenes:
      - id: insert
        audio: camera
        layers: [{type: video, full_frame: true, file: source.mp4}]
`)
	for _, order := range []string{"replace first", "delete first", "simultaneous"} {
		t.Run(order, func(t *testing.T) {
			s := testEditor(t)
			if err := os.WriteFile(s.path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			clean := previewCleanup(t, s, copy.File)
			if clean.Status != "verified" || clean.Proof == "" {
				t.Fatal("missing preflight for unused candidate")
			}
			api := replacementAPI{t, s}
			change := api.preview(assetReplacementRequest{File: "source.mp4", Replacement: copy.File, Mode: "all", Revision: clean.Revision}, 1)
			var replaced bool
			switch order {
			case "replace first":
				api.post(change, http.StatusOK, nil)
				cleanupPost(t, s, clean.deleteBody(), http.StatusConflict, nil)
				replaced = true
			case "delete first":
				cleanupPost(t, s, clean.deleteBody(), http.StatusOK, nil)
				api.post(change, http.StatusUnprocessableEntity, nil)
			default:
				payload, err := json.Marshal(change)
				if err != nil {
					t.Fatal(err)
				}
				replace := assetRequest(s, "/api/assets/replace", http.MethodPost, payload)
				remove := assetRequest(s, cleanupPath, http.MethodPost, []byte(clean.deleteBody()))
				start := make(chan struct{})
				run := func(req *http.Request) <-chan int {
					result := make(chan int, 1)
					go func() {
						<-start
						res := httptest.NewRecorder()
						s.ServeHTTP(res, req)
						result <- res.Code
					}()
					return result
				}
				changes, deletions := run(replace), run(remove)
				close(start)
				changeCode, deleteCode := <-changes, <-deletions
				replaced = changeCode == http.StatusOK
				if !(replaced && (deleteCode == 409 || deleteCode == 429) || deleteCode == 200 && (changeCode == 422 || changeCode == 429)) {
					t.Fatalf("concurrent replace HTTP %d, delete HTTP %d", changeCode, deleteCode)
				}
			}
			cfg, rev, err := s.read()
			if err != nil || (rev != clean.Revision) != replaced || cfg.ReferencesAsset(copy.File) != replaced {
				t.Fatal("unexpected YAML contents after replace/delete conflict")
			}
			remaining, err := os.ReadFile(path)
			if replaced && (err != nil || !bytes.Equal(remaining, data)) || !replaced && !os.IsNotExist(err) {
				t.Fatal("file state disagrees with committed YAML")
			}
		})
	}
}

func TestAssetOptimizationCleanupHonorsConfigurationTransaction(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	optimizationFixture(t, dir, "source.mp4", "testsrc2=size=96x64:rate=15", "1.1")
	s := testEditor(t)
	copy := createCleanupCopy(t, s)
	plan := previewCleanup(t, s, copy.File)
	// Another editor for the same configuration shares the on-disk gate,
	// but does not share this server's in-memory mutexes.
	func() {
		tx, err := openBundleTransaction(s.path)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.close()
		cleanupPost(t, s, plan.deleteBody(), http.StatusConflict, nil)
		if err := tx.begin(); err != nil {
			t.Fatal(err)
		}
	}()
	cleanupPost(t, s, plan.deleteBody(), http.StatusConflict, nil)
	if err := RecoverSolutionBundle(s.path); err != nil {
		t.Fatal(err)
	}
	cleanupPost(t, s, plan.deleteBody(), http.StatusOK, nil)
}
