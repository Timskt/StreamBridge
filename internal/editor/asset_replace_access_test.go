//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"streambridge/internal/config"
)

func TestAssetReplacementAccessMatrix(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	accounts := []monitorAccount{
		{ID: "operator-view", Role: "viewer", Code: rand.Text(), Streams: []string{"camera/main"}},
		{ID: "health-monitor", Role: "observer", Code: rand.Text(), Streams: []string{"camera/main"}},
		{ID: "workflow-input", Role: "integration", Code: rand.Text(), Write: []string{"web:fixture"}},
	}
	accountJSON, err := json.Marshal(accounts)
	if err != nil || s.ConfigureAccounts(string(accountJSON)) != nil {
		t.Fatal("configure local role fixtures")
	}
	assets := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", assets)
	const original, replacement = "before.png", "after.png"
	for _, name := range []string{original, replacement} {
		writeAssetTestImage(t, filepath.Join(assets, name))
	}
	cfg := config.Config{RTSPListen: "127.0.0.1:8554", Filters: []config.Filter{{ID: "main", Layers: []config.FilterLayer{{Type: "image", File: original}}}},
		Sources: []config.Source{{ID: "camera", URL: "rtsp://127.0.0.1:9/synthetic", RTSPOutputs: []config.RTSPOutput{{Path: "main", Filter: "main", Username: "reader", Password: rand.Text()}}}}}
	raw := historyYAML(t, cfg)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal("write local asset configuration")
	}
	revision := s.revision(raw)
	inspect := assetReplacementRequest{Action: "inspect", Revision: revision, File: original}
	preview := assetReplacementRequest{Action: "preview", Revision: revision, File: original, Replacement: replacement, Mode: "all"}
	post := func(t *testing.T, input assetReplacementRequest, code, origin string, want int) []byte {
		t.Helper()
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, s.Address()+"/api/assets/replace", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		if code != "" {
			req.Header.Set("Authorization", "Bearer "+code)
		}
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s: got HTTP %d, want %d: %s", input.Action, res.Code, want, res.Body.Bytes())
		}
		if want >= 400 && (bytes.Contains(res.Body.Bytes(), []byte(input.File)) || bytes.Contains(res.Body.Bytes(), []byte(revision))) {
			t.Fatal("denied replacement exposed asset or revision details")
		}
		return res.Body.Bytes()
	}
	var planned struct{ Plan string }
	if err := json.Unmarshal(post(t, preview, s.code, s.Address(), http.StatusOK), &planned); err != nil || len(planned.Plan) != 64 {
		t.Fatal("editor did not receive a valid preflight plan")
	}
	save := preview
	save.Action, save.Plan = "save", planned.Plan
	for _, role := range []struct {
		name   string
		code   string
		status int
	}{
		{"anonymous", "", http.StatusUnauthorized},
		{"invalid-code", rand.Text(), http.StatusUnauthorized},
		{"read-only", s.readOnlyCode, http.StatusForbidden},
		{"viewer", accounts[0].Code, http.StatusForbidden},
		{"observer", accounts[1].Code, http.StatusForbidden},
		{"integration", accounts[2].Code, http.StatusForbidden},
	} {
		t.Run(role.name, func(t *testing.T) {
			for _, input := range []assetReplacementRequest{inspect, preview, save} {
				post(t, input, role.code, s.Address(), role.status)
			}
		})
	}
	t.Run("editor-cross-origin", func(t *testing.T) {
		for _, input := range []assetReplacementRequest{inspect, preview, save} {
			post(t, input, s.code, "https://other.example", http.StatusForbidden)
		}
	})
	if after, err := os.ReadFile(s.path); err != nil || !bytes.Equal(after, raw) {
		t.Fatal("a denied request changed the saved configuration")
	}
	t.Run("editor", func(t *testing.T) {
		for _, input := range []assetReplacementRequest{inspect, preview, save} {
			post(t, input, s.code, s.Address(), http.StatusOK)
		}
	})
	current, _, err := s.read()
	if err != nil || len(current.Filters) != 1 || len(current.Filters[0].Layers) != 1 || current.Filters[0].Layers[0].File != replacement {
		t.Fatal("editor replacement did not save the candidate")
	}
}
