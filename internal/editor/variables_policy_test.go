package editor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func namespaceDocument(t *testing.T, s *Server) document {
	t.Helper()
	initial := current(t, s)
	initial.Config = mask(config.Config{Sources: []config.Source{exampleSource("one")}}, "").Config
	initial.Config.SIP.ListenAddress = "127.0.0.1:5060"
	initial.Config.Sources[0].Key = ""
	initial.Config.Sources[0].Targets[0].Key = ""
	return initial
}

func TestVariableNamespaceConfigAPI(t *testing.T) {
	s := testEditor(t)
	initial := namespaceDocument(t, s)
	for _, invalid := range []config.VariableScopes{{"web"}, {"user.line1", "user.line1"}} {
		initial.Config.VariableNamespaces = invalid
		api(t, s, "save", &initial, http.StatusBadRequest)
	}
	initial.Config.VariableNamespaces = config.VariableScopes{"user.line1"}
	if app.Lite {
		api(t, s, "save", &initial, http.StatusUnprocessableEntity)
		if app.CheckFeatures(&config.Config{VariableNamespaces: initial.Config.VariableNamespaces}) == nil {
			t.Fatal("Lite accepted custom variable namespaces")
		}
		return
	}
	var preview configPreview
	if err := json.Unmarshal(api(t, s, "preview", &initial, 200), &preview); err != nil || !preview.Restart {
		t.Fatal("expected restart preview", err)
	}
	api(t, s, "save", &initial, 200)
	saved := current(t, s)
	if !slices.Equal(saved.Config.VariableNamespaces, initial.Config.VariableNamespaces) || len(saved.ActiveVariableNamespaces) != 0 {
		t.Fatal("save must not enable new namespaces before restart")
	}
	old := saved
	old.Config.VariableNamespaces = nil
	old.Config.LogLevel = "debug"
	api(t, s, "save", &old, 200)
	cfg, _, err := s.read()
	if err != nil || !slices.Equal(cfg.VariableNamespaces, initial.Config.VariableNamespaces) || cfg.Sources[0].URL != "${CAMERA_URL}" || cfg.Sources[0].Targets[0].Password != "${GB_PASSWORD}" {
		t.Fatal("legacy save lost declarations or environment references", err)
	}
	if err := s.ConfigureVariableNamespaces(nil); err != nil {
		t.Fatal(err)
	}
	current := current(t, s)
	if !slices.Equal(current.ActiveVariableNamespaces, initial.Config.VariableNamespaces) {
		t.Fatal("standalone startup missed YAML declarations")
	}
	exported := api(t, s, "export", &current, 200)
	if !bytes.Contains(exported, []byte("variable_namespaces:")) || !bytes.Contains(exported, []byte("user.line1")) || !bytes.Contains(exported, []byte("${GB_PASSWORD}")) {
		t.Fatal("safe export lost declarations or placeholders")
	}
}

func TestVariablePersistenceConfigAPI(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "1")
	s := testEditor(t)
	initial := current(t, s)
	if initial.Config.VariablePersistence != nil || initial.VariablePersistenceDefault == app.Lite {
		t.Fatal("missing optional field or incorrect legacy default")
	}
	enabled := true
	initial.Config = mask(config.Config{Sources: []config.Source{exampleSource("one")}}, "").Config
	initial.Config.SIP.ListenAddress = "127.0.0.1:5060"
	initial.Config.Sources[0].Key = ""
	initial.Config.Sources[0].Targets[0].Key = ""
	initial.Config.VariablePersistence = &enabled
	wantStatus := http.StatusOK
	if app.Lite {
		wantStatus = http.StatusUnprocessableEntity
	}
	api(t, s, "save", &initial, wantStatus)
	if !app.Lite {
		if got := current(t, s); got.Config.VariablePersistence == nil || !*got.Config.VariablePersistence {
			t.Fatal("enabled setting missing on readback")
		}
		api(t, s, "save", &initial, http.StatusConflict)
	}
	enabled = false
	initial.Revision = current(t, s).Revision
	var saved document
	if err := json.Unmarshal(api(t, s, "save", &initial, http.StatusOK), &saved); err != nil || saved.Config.VariablePersistence == nil || *saved.Config.VariablePersistence {
		t.Fatal("explicit false lost", err)
	}
	exported := api(t, s, "export", &saved, http.StatusOK)
	if !bytes.Contains(exported, []byte("variable_persistence: false")) || !bytes.Contains(exported, []byte("${CAMERA_URL}")) {
		t.Fatal("YAML template lost disabled policy or environment reference")
	}
	saved.Config.VariablePersistence = nil // old configuration clients
	saved.Config.LogLevel = "debug"
	api(t, s, "save", &saved, http.StatusOK)
	cfg, _, err := s.read()
	if err != nil || cfg.VariablePersistence == nil || cfg.PersistVariables() {
		t.Fatal("older client changed variable persistence policy", err)
	}
	other := cfg
	other.VariablePersistence = nil
	if app.RequiresRestart(&cfg, &other) == app.Lite {
		t.Fatal("restart policy does not match the effective value")
	}
	response := httptest.NewRecorder()
	request := localRequest(s, "/api/save", []byte("{}"))
	request.Header.Set("Origin", "https://example.invalid")
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatal("cross-origin save was accepted", response.Code)
	}
}
