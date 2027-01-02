package editor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestDigitalPresetDocumentAndHistory(t *testing.T) {
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	cfg.Sources[0].URL = "${PRESET_CAMERA}"
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	doc := current(t, s)
	entry := config.DigitalPreset{ID: "door", Name: "入口", X: 32, Y: 8, Width: 320, Height: 180}
	doc.Config.DigitalPresets = []config.DigitalPreset{entry}
	cfg.DigitalPresets = doc.Config.DigitalPresets
	if err := app.CheckFeatures(&cfg); err != nil {
		t.Fatalf("metadata alone unexpectedly requires media processing: %v", err)
	}
	if app.Lite {
		cfg.Filters = []config.Filter{{ID: "processing"}}
		if app.CheckFeatures(&cfg) == nil {
			t.Fatal("the library enabled processing on a lite edition")
		}
	}
	preview := api(t, s, "preview", &doc, http.StatusOK)
	if !bytes.Contains(preview, []byte("digital_presets[0].width")) || bytes.Contains(preview, []byte(entry.Name)) || bytes.Contains(preview, []byte(`"restart":true`)) {
		t.Fatal("library diff must report only field names and require no restart")
	}
	api(t, s, "save", &doc, http.StatusOK)
	api(t, s, "save", &doc, http.StatusConflict)
	doc = current(t, s)
	if !slices.Equal(doc.Config.DigitalPresets, []config.DigitalPreset{entry}) {
		t.Fatal("saved geometry was not returned")
	}
	check := func(cfg config.Config, err error) {
		t.Helper()
		if err != nil || !slices.Equal(cfg.DigitalPresets, []config.DigitalPreset{entry}) || cfg.Sources[0].URL != "${PRESET_CAMERA}" {
			t.Fatalf("portable library round trip: %v", err)
		}
	}
	check(parseImportedTemplate(api(t, s, "export", &doc, http.StatusOK)))
	check(parseBundle(api(t, s, "bundle/export", nil, http.StatusOK)))
	doc.Config.DigitalPresets[0].Width = 101
	for _, path := range []string{"save", "export", "validate"} {
		api(t, s, path, &doc, http.StatusBadRequest)
	}
	doc.Config.DigitalPresets = nil
	doc.Config.LogLevel = "info"
	api(t, s, "save", &doc, http.StatusOK)
	doc = current(t, s)
	if !slices.Equal(doc.Config.DigitalPresets, []config.DigitalPreset{entry}) {
		t.Fatal("old clients must preserve the library when the field is omitted")
	}
	doc.Config.DigitalPresets = []config.DigitalPreset{}
	api(t, s, "save", &doc, http.StatusOK)
	empty := current(t, s)
	if len(empty.Config.DigitalPresets) != 0 {
		t.Fatal("explicit empty library did not clear entries")
	}
	api(t, s, "restore", &document{Restore: doc.Revision, Revision: empty.Revision}, http.StatusOK)
	if !slices.Equal(current(t, s).Config.DigitalPresets, []config.DigitalPreset{entry}) {
		t.Fatal("history restore lost the library")
	}
}

func TestDigitalPresetTriggerRevisionAndVirtualChannel(t *testing.T) {
	if app.Lite {
		t.Skip("scene processing requires the standard edition")
	}
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	cfg.Sources[0].RTSPOutputs[0].Filter = "main"
	cfg.Sources[0].VirtualChannels = []config.VirtualChannel{{ID: "v", Filter: "main", Width: 640, Height: 360}}
	cfg.Filters = []config.Filter{{ID: "main", Layers: []config.FilterLayer{{Type: "mask", Width: 64, Height: 48}},
		DirectorScenes: []config.DirectorScene{{ID: "desk", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 90}}}}}}
	raw := historyYAML(t, cfg)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	stopHistoryGateway(t, s, raw)
	call := func(revision string, virtual bool, want int) {
		t.Helper()
		command := map[string]string{"source": "camera", "filter": "main", "action": "trigger", "mode": "set", "scene": "desk", "id": "manual", "revision": revision}
		if virtual {
			command["source"], command["filter"] = "camera#v", "virtual-camera-v"
		}
		data, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/director", data))
		if w.Code != want {
			t.Fatalf("scene command status %d, want %d", w.Code, want)
		}
		var response struct{ Code string }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || (response.Code == "scene_config_conflict") != (want == http.StatusConflict) {
			t.Fatalf("invalid scene revision conflict response for HTTP %d", want)
		}
	}
	doc := current(t, s)
	doc.Config.DigitalPresets = []config.DigitalPreset{{ID: "desk", Width: 320, Height: 180}}
	api(t, s, "save", &doc, http.StatusOK)
	call(doc.Revision, false, http.StatusConflict)
	doc = current(t, s)
	call(doc.Revision, false, http.StatusConflict)
	api(t, s, "reload", &doc, http.StatusOK)
	running, ok := s.gateway.ConfigSnapshot()
	if !ok || !slices.Equal(running.DigitalPresets, doc.Config.DigitalPresets) {
		t.Fatal("applied configuration is missing saved geometry")
	}
	doc.Config.Filters[0].DirectorScenes[0].Layers[0].Width = 320
	api(t, s, "save", &doc, http.StatusOK)
	doc = current(t, s)
	call(doc.Revision, true, http.StatusConflict)
	api(t, s, "reload", &doc, http.StatusOK)
	status, err := s.gateway.DirectScene(app.DirectorCommand{Source: "camera", Filter: "main", Action: "status"})
	if err != nil || status.Scene != "" || status.Activation != "" || status.State != "idle" {
		t.Fatalf("editing the library started an activation or worker: %v, %q", err, status.State)
	}
	call(doc.Revision, false, http.StatusOK)
	call(doc.Revision, true, http.StatusOK)
	// Two tabs may call the same scene. Late cancellation must only remove
	// the caller's own activation on the selected rendition.
	running, ok = s.gateway.ConfigSnapshot()
	if !ok {
		t.Fatal("gateway configuration unavailable")
	}
	for _, route := range [][2]string{{"camera", "main"}, {"camera#v", "virtual-camera-v"}} {
		request := func(command app.DirectorCommand, wantID string) {
			t.Helper()
			command.Source, command.Filter = route[0], route[1]
			result, err := s.gateway.DirectEditorScene(command, &running)
			if err != nil || result.Activation != wantID || result.State != "idle" {
				t.Fatalf("%s unexpectedly changed activation on %s: %v", command.Action, route[0], err)
			}
		}
		request(app.DirectorCommand{Action: "trigger", Mode: "set", Scene: "desk", ID: "second"}, "second")
		request(app.DirectorCommand{Action: "cancel", ID: "manual"}, "second")
		request(app.DirectorCommand{Action: "cancel", ID: "second"}, "")
	}
}

func TestDigitalPresetConflictCodes(t *testing.T) {
	for _, cause := range []error{app.ErrSceneRevision, app.ErrOutputMotionConfig, app.ErrSceneConflict, app.ErrOutputMotionBinding, app.ErrSceneUnavailable} {
		w := httptest.NewRecorder()
		directorError(w, cause)
		var response struct{ Code, Error string }
		wantRevision := cause == app.ErrSceneRevision || cause == app.ErrOutputMotionConfig
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Error == "" || (response.Code == "scene_config_conflict") != wantRevision {
			t.Fatalf("wrong classification of director conflict %v", cause)
		}
	}
}
