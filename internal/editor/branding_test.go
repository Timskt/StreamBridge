package editor

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func TestEditorBrandingRoundTripKeepsLiveMediaSettings(t *testing.T) {
	before := config.Config{
		Branding: config.Branding{Name: "流桥值守", Theme: "system", LogoFile: "logo.jpg", Accent: "#118877"},
		Sources:  []config.Source{{ID: "camera", URL: "rtsp://127.0.0.1:8554/camera", RTSPOutputs: []config.RTSPOutput{{Path: "camera", Username: "viewer", Password: "fixture-only-password"}}}},
	}
	doc := mask(before, "revision")
	after, err := doc.Config.restore(before)
	if err != nil || after.Branding != before.Branding {
		t.Fatalf("branding was lost during editor round trip: %+v %v", after.Branding, err)
	}
	after.Branding.Name = "新名称"
	after.Branding.Theme = "dark"
	if app.RequiresRestart(&before, &after) {
		t.Fatal("browser branding requested a gateway restart")
	}
}

func TestPublicLoginBrandOnlyExposesChosenTextAndPixels(t *testing.T) {
	s := testEditor(t)
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	path := filepath.Join(root, "cover.png")
	writeAssetTestImage(t, path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, []byte("private-metadata")...), 0600); err != nil {
		t.Fatal(err)
	}
	get := func(path string, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, s.Address()+path, nil))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("login route status %d", w.Code)
		}
		return w.Body.Bytes()
	}
	private := "branding:\n  logo_file: private.png\n  name: Internal\n"
	if err := os.WriteFile(s.path, []byte(private), 0600); err != nil {
		t.Fatal(err)
	}
	if string(bytes.TrimSpace(get("/login-brand.json", 200))) != "{}" {
		t.Fatal("exposed private branding")
	}
	get("/login-logo", 404)
	get("/login-logo?file=private.png", 404)
	get("/api/assets/content?file=cover.png", 401)
	public := private + "  login_name: 大厅\n  login_title: 登录\n  login_description: 视频监控\n  login_logo_file: cover.png\n"
	if err := s.save([]byte(public), s.revision([]byte(private))); err != nil {
		t.Fatal(err)
	}
	var view loginAppearance
	data = get("/login-brand.json", 200)
	if json.Unmarshal(data, &view) != nil || view != (loginAppearance{Name: "大厅", Title: "登录", Description: "视频监控", Logo: assets.Enabled}) || bytes.Contains(data, []byte("png")) || bytes.Contains(data, []byte("Internal")) {
		t.Fatal("invalid login projection")
	}
	if assets.Enabled {
		data = get("/login-logo", 200)
		if _, err := png.Decode(bytes.NewReader(data)); err != nil || bytes.Contains(data, []byte("private-metadata")) {
			t.Fatal("logo was not re-encoded")
		}
		r := assetRequest(s, "/api/assets/delete?file=cover.png", http.MethodPost, nil)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 409 {
			t.Fatalf("deleting a referenced login logo returned %d", w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodGet, s.Address()+"/login-brand.json", nil)
	r.Header.Set("Origin", "https://other.invalid")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("accepted cross-origin fetch")
	}
	if err := s.save([]byte(private), s.revision([]byte(public))); err != nil {
		t.Fatal(err)
	}
	get("/login-logo", 404)
}
