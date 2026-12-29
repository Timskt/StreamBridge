package editor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
)

func TestYAMLTemplateImportPreviewSaveAndConflict(t *testing.T) {
	s := testEditor(t)
	const existing = "existing-synthetic-secret"
	source := exampleSource("camera")
	source.Targets[0].Password = existing
	cfg := config.Config{SchemaVersion: 1, SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{source}}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	doc := current(t, s)
	exported := api(t, s, "export", &doc, http.StatusOK)
	if bytes.Contains(exported, []byte(existing)) || !bytes.Contains(exported, []byte("${CAMERA_1_GB_1_PASSWORD}")) {
		t.Fatal("export retained a plaintext credential")
	}
	upload := append(bytes.Clone(exported), []byte("# uploaded-note-only\n")...)
	post := func(path, revision string, body []byte, status int) []byte {
		t.Helper()
		return assertTemplateImport(t, s, templateImportRequest(s, path, revision, body), status, existing, "uploaded-note-only")
	}
	previewBody := post("", doc.Revision, upload, http.StatusOK)
	var preview configImportPreview
	if json.Unmarshal(previewBody, &preview) != nil || !preview.Valid || len(preview.Changes) == 0 {
		t.Fatal("missing import preview")
	}
	if bytes.Contains(previewBody, []byte("${CAMERA_1_GB_1_PASSWORD}")) {
		t.Fatal("preview returned configuration values")
	}
	if disk, err := os.ReadFile(s.path); err != nil || !bytes.Equal(disk, raw) {
		t.Fatal("preview changed the file")
	}
	post("?mode=save", "", upload, http.StatusConflict)
	post("?mode=save", doc.Revision, upload, http.StatusOK)
	disk, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(disk, []byte(existing)) || bytes.Contains(disk, []byte("uploaded-note-only")) ||
		!bytes.Contains(disk, []byte("${CAMERA_1_GB_1_PASSWORD}")) || !bytes.Contains(disk, []byte("${CAMERA_URL}")) {
		t.Fatal("import did not replace the configuration with its validated values")
	}
	post("?mode=save", doc.Revision, upload, http.StatusConflict)
	api(t, s, "restore", &document{Restore: doc.Revision, Revision: s.revision(disk)}, http.StatusOK)
	if restored, err := os.ReadFile(s.path); err != nil || !bytes.Equal(restored, raw) {
		t.Fatal("unable to restore the previous file")
	}
}

func TestYAMLTemplateImportRejectsUnsafeRequests(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = "readonly-test-only"
	const synthetic = "plaintext-marker"
	for _, tc := range []struct {
		name, query, origin, auth, mediaType string
		status                               int
	}{
		{name: "cross origin", origin: "http://elsewhere.invalid", status: http.StatusForbidden},
		{name: "missing origin", origin: "missing", status: http.StatusForbidden},
		{name: "unauthenticated", auth: "missing", status: http.StatusUnauthorized},
		{name: "read only", auth: "Bearer readonly-test-only", status: http.StatusForbidden},
		{name: "content type", mediaType: "text/plain", status: http.StatusForbidden},
		{name: "mode", query: "?mode=other", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := templateImportRequest(s, tc.query, "new", []byte(synthetic))
			for key, value := range map[string]string{"Origin": tc.origin, "Authorization": tc.auth, "Content-Type": tc.mediaType} {
				if value == "missing" {
					req.Header.Del(key)
				} else if value != "" {
					req.Header.Set(key, value)
				}
			}
			assertTemplateImport(t, s, req, tc.status, synthetic)
		})
	}
	assertTemplateImport(t, s, templateImportRequest(s, "", "new", bytes.Repeat([]byte{'x'}, maxConfigTemplateBytes+1)), http.StatusRequestEntityTooLarge)
	for _, input := range []string{
		"unknown_" + synthetic + ": true\n",
		"sources: []\nsources: []\n",
		"sources: []\n---\n" + synthetic + ": true\n",
		"schema_version: 999\nsources: []\n",
		"sources:\n  - id: cam\n    url: rtsp://host/" + synthetic + "\n",
		"sources:\n  - id: cam\n    url: ${URL}\n    onvif: {endpoint: 'http://user:" + synthetic + "@host/service'}\n",
		"sources:\n  - id: cam\n    url: ${URL}\n    rtsp_outputs: [{path: '/path?token=" + synthetic + "', username: '${RTSP_USER}', password: '${RTSP_PASSWORD}'}]\n",
	} {
		assertTemplateImport(t, s, templateImportRequest(s, "?mode=save", "new", []byte(input)), http.StatusUnprocessableEntity, synthetic)
	}
	if _, err := os.Stat(s.path); !os.IsNotExist(err) {
		t.Fatal("invalid request changed the file")
	}
}

func TestYAMLTemplateImportReportsApplicationRelativeToRunningConfig(t *testing.T) {
	s := historyEditor(t)
	running, ok := s.gateway.ConfigSnapshot()
	if !ok {
		t.Fatal("running configuration is unavailable")
	}
	running.Sources[0].URL = "${IMPORT_STATUS_CAMERA}"
	template(&running)
	running.RTSPListen = "127.0.0.1:8554"
	restart, err := yaml.Marshal(running)
	if err != nil {
		t.Fatal(err)
	}
	if err := running.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, restart, 0600); err != nil {
		t.Fatal(err)
	}
	revision := s.revision(restart)
	getPreview := func() configImportPreview {
		t.Helper()
		body := assertTemplateImport(t, s, templateImportRequest(s, "", revision, restart), http.StatusOK)
		var preview configImportPreview
		if err := json.Unmarshal(body, &preview); err != nil {
			t.Fatal(err)
		}
		return preview
	}
	if preview := getPreview(); preview.Application != "invalid" {
		t.Fatal("missing runtime validation status")
	}
	t.Setenv("IMPORT_STATUS_CAMERA", "rtsp://127.0.0.1:8554/synthetic")
	t.Setenv("CAMERA_2_RTSP_URL", "rtsp://127.0.0.1:8554/second")
	for _, i := range []string{"1", "2"} {
		t.Setenv("CAMERA_"+i+"_OUTPUT_1_USERNAME", "test")
		t.Setenv("CAMERA_"+i+"_OUTPUT_1_PASSWORD", "test")
	}
	if preview := getPreview(); preview.Application != "restart" || !preview.Restart || len(preview.Changes) != 0 {
		t.Fatal("restart was not evaluated against the running configuration")
	}
}

func templateImportRequest(s *Server, query, revision string, body []byte) *http.Request {
	r := localRequest(s, "/api/config/import"+query, body)
	r.Header.Set("Content-Type", "application/yaml; charset=utf-8")
	r.Header.Set("X-Config-Revision", revision)
	return r
}

func assertTemplateImport(t *testing.T, s *Server, r *http.Request, status int, forbidden ...string) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("template import HTTP %d, want %d", w.Code, status)
	}
	for _, value := range forbidden {
		if bytes.Contains(w.Body.Bytes(), []byte(value)) {
			t.Fatal("template import response contained a sensitive value")
		}
	}
	return w.Body.Bytes()
}
