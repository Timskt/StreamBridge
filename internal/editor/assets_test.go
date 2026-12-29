package editor

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"streambridge/internal/assets"
)

func writeAssetTestImage(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	img.Set(0, 0, color.NRGBA{R: 20, G: 60, B: 100, A: 255})
	if err := png.Encode(file, img); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func assetRequest(s *Server, path, method string, body []byte) *http.Request {
	request := httptest.NewRequest(method, s.Address()+path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", s.Address())
	request.Header.Set("Authorization", "Bearer "+s.Code())
	return request
}

func TestAssetAPIReadOnlyListProbeAndErrors(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	s := testEditor(t)
	directory := t.TempDir()
	writeAssetTestImage(t, filepath.Join(directory, "logo.png"))
	if err := os.WriteFile(filepath.Join(directory, "clip.mp4"), []byte("probe is explicit"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"status.txt":     "温度 21.4°C",
		"telemetry.json": "{\"temperature\":21.4}",
		"invalid.json":   "[1,2,3]",
		"font.ttf":       "catalog size only",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	request := assetRequest(s, "/api/assets", http.MethodGet, nil)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET assets returned %d and headers %#v: %s", response.Code, response.Header(), response.Body.String())
	}
	var catalog struct {
		Available     bool `json:"available"`
		ReadOnly      bool `json:"read_only"`
		ImportEnabled bool `json:"import_enabled"`
		Items         []struct {
			File          string `json:"file"`
			Validated     bool   `json:"validated"`
			ProbeRequired bool   `json:"probe_required"`
			Width         int    `json:"width"`
			Height        int    `json:"height"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if !catalog.Available || !catalog.ReadOnly || !catalog.ImportEnabled || len(catalog.Items) != 6 {
		t.Fatalf("unexpected catalog response: %#v", catalog)
	}
	byName := map[string]struct {
		File          string `json:"file"`
		Validated     bool   `json:"validated"`
		ProbeRequired bool   `json:"probe_required"`
		Width         int    `json:"width"`
		Height        int    `json:"height"`
	}{}
	for _, item := range catalog.Items {
		byName[item.File] = struct {
			File          string `json:"file"`
			Validated     bool   `json:"validated"`
			ProbeRequired bool   `json:"probe_required"`
			Width         int    `json:"width"`
			Height        int    `json:"height"`
		}{item.File, item.Validated, item.ProbeRequired, item.Width, item.Height}
	}
	if logo := byName["logo.png"]; !logo.Validated || logo.Width != 32 || logo.Height != 24 {
		t.Fatalf("image validation missing: %#v", logo)
	}
	if video := byName["clip.mp4"]; video.Validated || !video.ProbeRequired {
		t.Fatalf("GET unexpectedly probed video: %#v", video)
	}
	if text := byName["status.txt"]; !text.Validated {
		t.Fatalf("UTF-8 text was rejected: %#v", text)
	}
	if data := byName["telemetry.json"]; !data.Validated {
		t.Fatalf("JSON object was rejected: %#v", data)
	}
	if data := byName["invalid.json"]; data.Validated {
		t.Fatalf("JSON array was accepted as overlay data: %#v", data)
	}
	if font := byName["font.ttf"]; !font.Validated {
		t.Fatalf("bounded font entry was rejected: %#v", font)
	}

	probeBody, err := json.Marshal(map[string]string{"file": "logo.png"})
	if err != nil {
		t.Fatal(err)
	}
	request = assetRequest(s, "/api/assets/probe", http.MethodPost, probeBody)
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"read_only":true`) || !strings.Contains(response.Body.String(), `"validated":true`) {
		t.Fatalf("POST image probe returned %d: %s", response.Code, response.Body.String())
	}
	for _, secret := range []string{directory, s.Code()} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatalf("asset API disclosed a directory or editor secret")
		}
	}
	request = assetRequest(s, "/api/assets/probe", http.MethodPost, []byte("{\"file\":\"telemetry.json\"}"))
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "\"kind\":\"json\"") {
		t.Fatalf("POST JSON object validation returned %d: %s", response.Code, response.Body.String())
	}

	request = assetRequest(s, "/api/assets/probe", http.MethodPost, []byte(`{"file":"../outside.png"}`))
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unsafe path returned %d: %s", response.Code, response.Body.String())
	}
	request = assetRequest(s, "/api/assets/probe", http.MethodPost, []byte(`{"file":"clip.mp4"}`))
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable && response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid local video returned %d: %s", response.Code, response.Body.String())
	}
}

func TestAssetAPIMissingDirectoryAndMethodProtection(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	s := testEditor(t)
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, assetRequest(s, "/api/assets", http.MethodGet, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"reason":"directory_not_configured"`) {
		t.Fatalf("missing directory returned %d: %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	s.ServeHTTP(response, assetRequest(s, "/api/assets", http.MethodPost, []byte(`{}`)))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST catalog returned %d: %s", response.Code, response.Body.String())
	}
	request := assetRequest(s, "/api/assets/probe", http.MethodPost, []byte(`{}`))
	request.Header.Set("Origin", "https://other.example")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin probe returned %d: %s", response.Code, response.Body.String())
	}
}

func TestAssetAPIRequiresEditorAuthentication(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	s := testEditor(t)
	request := assetRequest(s, "/api/assets", http.MethodGet, nil)
	request.Header.Del("Authorization")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET returned %d: %s", response.Code, response.Body.String())
	}
}

func TestAssetContentAuthenticatedImageSnapshot(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	s := testEditor(t)
	directory := t.TempDir()
	writeAssetTestImage(t, filepath.Join(directory, "logo.png"))
	if err := os.WriteFile(filepath.Join(directory, "secret.txt"), []byte("private-local-text"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "bad.png"), []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	wanted, err := os.ReadFile(filepath.Join(directory, "logo.png"))
	if err != nil {
		t.Fatal(err)
	}
	request := assetRequest(s, "/api/assets/content?file=logo.png", http.MethodGet, nil)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), wanted) {
		t.Fatalf("image snapshot returned %d and %d bytes", response.Code, response.Body.Len())
	}
	if response.Header().Get("Content-Type") != "image/png" || response.Header().Get("Content-Length") != strconv.Itoa(len(wanted)) || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("image snapshot has unsafe headers: %#v", response.Header())
	}
	for _, test := range []struct {
		name   string
		file   string
		want   int
		mutate func(*http.Request)
	}{
		{name: "unauthenticated", file: "logo.png", want: http.StatusUnauthorized, mutate: func(r *http.Request) { r.Header.Del("Authorization") }},
		{name: "cross-origin", file: "logo.png", want: http.StatusForbidden, mutate: func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") }},
		{name: "text-content", file: "secret.txt", want: http.StatusUnprocessableEntity},
		{name: "malformed-image", file: "bad.png", want: http.StatusUnprocessableEntity},
		{name: "traversal", file: "../outside.png", want: http.StatusBadRequest},
		{name: "url", file: "https://example.invalid/logo.png", want: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := assetRequest(s, "/api/assets/content?file="+test.file, http.MethodGet, nil)
			if test.mutate != nil {
				test.mutate(request)
			}
			response := httptest.NewRecorder()
			s.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatalf("got %d, want %d: %s", response.Code, test.want, response.Body.String())
			}
			for _, secret := range []string{directory, "private-local-text", s.Code()} {
				if strings.Contains(response.Body.String(), secret) {
					t.Fatal("image error disclosed a path, secret or text asset")
				}
			}
		})
	}
}

func TestAssetImportNoOverwriteAndPartialFailureCleanup(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	s := testEditor(t)
	directory := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	img := image.NewNRGBA(image.Rect(0, 0, 24, 16))
	img.Set(2, 2, color.NRGBA{R: 200, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	body := bytes.Clone(encoded.Bytes())
	request := assetRequest(s, "/api/assets/import?file=unauth.png", http.MethodPost, body)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Del("Authorization")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated import returned %d: %s", response.Code, response.Body.String())
	}
	request = assetRequest(s, "/api/assets/import?file=wrong-type.png", http.MethodPost, body)
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("wrong import content type returned %d: %s", response.Code, response.Body.String())
	}
	request = assetRequest(s, "/api/assets/import?file=imported.png", http.MethodPost, body)
	request.Header.Set("Content-Type", "application/octet-stream")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), "\"imported\":true") {
		t.Fatalf("valid import returned %d: %s", response.Code, response.Body.String())
	}
	stored, err := os.ReadFile(filepath.Join(directory, "imported.png"))
	if err != nil || !bytes.Equal(stored, body) {
		t.Fatalf("imported bytes changed: %v", err)
	}
	before := bytes.Clone(stored)
	request = assetRequest(s, "/api/assets/import?file=imported.png", http.MethodPost, []byte("replace"))
	request.Header.Set("Content-Type", "application/octet-stream")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	stored, err = os.ReadFile(filepath.Join(directory, "imported.png"))
	if response.Code != http.StatusConflict || err != nil || !bytes.Equal(before, stored) {
		t.Fatalf("duplicate import overwrote original data, status=%d err=%v", response.Code, err)
	}
	for _, test := range []struct {
		name string
		body []byte
	}{
		{name: "malformed.png", body: []byte("invalid image")},
		{name: "invalid.json", body: []byte("[1,2]")},
		{name: "oversized.txt", body: bytes.Repeat([]byte("x"), assets.MaxTextBytes+1)},
	} {
		request = assetRequest(s, "/api/assets/import?file="+test.name, http.MethodPost, test.body)
		request.Header.Set("Content-Type", "application/octet-stream")
		response = httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code < 400 {
			t.Errorf("invalid import %s returned %d", test.name, response.Code)
		}
		if _, err := os.Stat(filepath.Join(directory, test.name)); !os.IsNotExist(err) {
			t.Errorf("invalid import left visible file %s", test.name)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "imported.png" {
		t.Fatalf("failed import left temp files: %#v", entries)
	}
	request = assetRequest(s, "/api/assets/import?file=../escape.png", http.MethodPost, body)
	request.Header.Set("Content-Type", "application/octet-stream")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unsafe import returned %d: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), directory) {
		t.Fatal("import errors disclosed an absolute path")
	}
}

func TestAssetDeleteProtectsReferencesAndRemovesUnreferenced(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	s := testEditor(t)
	directory := t.TempDir()
	writeAssetTestImage(t, filepath.Join(directory, "logo.png"))
	writeAssetTestImage(t, filepath.Join(directory, "unused.png"))
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	if err := os.WriteFile(s.path, []byte("filters:\n  - id: hud\n    layers:\n      - type: image\n        file: logo.png\n      - {type: clock, font: clock.ttf, disabled: true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	request := assetRequest(s, "/api/assets/delete?file=logo.png", http.MethodPost, nil)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "asset_in_use") {
		t.Fatalf("referenced asset deletion returned %d: %s", response.Code, response.Body.String())
	}
	for _, name := range []string{"logo.PNG", "clock.ttf", "CLOCK.TTF"} {
		response = httptest.NewRecorder()
		s.ServeHTTP(response, assetRequest(s, "/api/assets/delete?file="+name, http.MethodPost, nil))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "asset_in_use") {
			t.Fatalf("missing reference protection for %q: %d", name, response.Code)
		}
	}
	request = assetRequest(s, "/api/assets/delete?file=unused.png", http.MethodPost, nil)
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"deleted":true`) {
		t.Fatalf("unreferenced asset deletion returned %d: %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(directory, "unused.png")); !os.IsNotExist(err) {
		t.Fatalf("unreferenced asset still exists, stat error=%v", err)
	}
}

func TestAssetVideoContentRangeAndHead(t *testing.T) {
	if !assets.Enabled {
		t.Skip("media assets are not present in the lite edition")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("local ffmpeg is unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("local ffprobe is unavailable")
	}
	s := testEditor(t)
	directory := t.TempDir()
	video := filepath.Join(directory, "preview.mp4")
	command := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=64x48:rate=10", "-t", "1", "-an", "-c:v", "mpeg4", "-q:v", "5", "-y", video)
	if err := command.Run(); err != nil {
		t.Skipf("local ffmpeg cannot create video: %v", err)
	}
	importDirectory := t.TempDir()
	videoBytes, err := os.ReadFile(video)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_ASSETS", importDirectory)
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	request := assetRequest(s, "/api/assets/import?file=preview.mp4", http.MethodPost, videoBytes)
	request.Header.Set("Content-Type", "application/octet-stream")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), "\"kind\":\"video\"") {
		t.Fatalf("valid video import returned %d: %s", response.Code, response.Body.String())
	}
	request = assetRequest(s, "/api/assets/content?file=preview.mp4", http.MethodGet, nil)
	request.Header.Set("Range", "bytes=0-31")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusPartialContent || response.Body.Len() != 32 || !strings.HasPrefix(response.Header().Get("Content-Range"), "bytes 0-31/") {
		t.Fatalf("video range returned %d and %d bytes: headers=%#v", response.Code, response.Body.Len(), response.Header())
	}
	request = assetRequest(s, "/api/assets/content?file=preview.mp4", http.MethodHead, nil)
	request.Header.Set("Range", "bytes=0-31")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusPartialContent || response.Body.Len() != 0 || response.Header().Get("Content-Range") == "" {
		t.Fatalf("video HEAD range returned %d and %d bytes: headers=%#v", response.Code, response.Body.Len(), response.Header())
	}
	request = assetRequest(s, "/api/assets/content?file=preview.mp4", http.MethodGet, nil)
	request.Header.Set("Range", "bytes=0-1,3-4")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("multi-range request returned %d: %s", response.Code, response.Body.String())
	}
}

func TestAssetCatalogReferenceDetailsAndUsage(t *testing.T) {
	if !assets.Enabled {
		t.Skip("assets require standard edition")
	}
	s := testEditor(t)
	directory := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	writeAssetTestImage(t, filepath.Join(directory, "logo.png"))
	info, err := os.Stat(filepath.Join(directory, "logo.png"))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"design.ttf": "fixture", "private.unsupported": "local data"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := `branding: {logo_file: logo.PNG, login_logo_file: logo.png}
filters:
  - id: example
    layers:
      - {type: image, file: logo.png}
      - {type: clock, font: design.ttf, disabled: true}
    scenes:
      - layers:
          - {type: image, file: logo.png}
    director_scenes:
      - id: guard
        layers:
          - {type: image, file: logo.png}
` + strings.Repeat("          - {type: image, file: logo.png}\n", maxAssetReferenceDetails)
	if err := os.WriteFile(s.path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	get := func(endpoint string) assetCatalogView {
		t.Helper()
		response := httptest.NewRecorder()
		s.ServeHTTP(response, assetRequest(s, endpoint, http.MethodGet, nil))
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "private.unsupported") || strings.Contains(response.Body.String(), directory) {
			t.Fatalf("catalog rejected or exposed hidden data, status %d", response.Code)
		}
		var listing assetCatalogView
		if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil {
			t.Fatal(err)
		}
		return listing
	}
	if plain := get("/api/assets"); plain.Usage != nil || plain.References != nil {
		t.Fatal("picker included dashboard metadata")
	}
	listing := get("/api/assets?references=1")
	if usage := listing.Usage; usage == nil || !usage.Complete || usage.Entries != 3 || usage.Bytes != info.Size()+17 {
		t.Fatalf("unexpected usage: %#v", usage)
	}
	if refs := listing.References; refs == nil || !refs.Complete || len(refs.Files) != 2 {
		t.Fatalf("unexpected references: %#v", refs)
	}
	logo := listing.References.Files["logo.png"]
	if logo == nil || logo.Count != maxAssetReferenceDetails+5 || len(logo.Items) != maxAssetReferenceDetails {
		t.Fatalf("reference detail cap: %#v", logo)
	}
	if got := logo.Items[:5]; got[0].Field != "logo_file" || got[1].Field != "login_logo_file" || got[2].Kind != "filter" || got[3].Kind != "schedule" || got[4].Kind != "director" || got[4].Scene != "guard" || got[4].Stage != "saved" {
		t.Fatalf("reference locations: %#v", got)
	}
	if font := listing.References.Files["design.ttf"]; font == nil || font.Count != 1 || font.Items[0].Field != "font" || font.Items[0].LayerIndex != 1 {
		t.Fatalf("disabled layer font: %#v", font)
	}
	if err := os.WriteFile(s.path, []byte("filters: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if refs := get("/api/assets?references=1").References; refs == nil || refs.Complete {
		t.Fatal("invalid disk configuration needs incomplete references")
	}
}
