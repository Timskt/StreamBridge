//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"net/http"
	"os"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestDirectorCruiseEditorSaveReloadAndRestart(t *testing.T) {
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	t.Setenv("CRUISE_SOURCE", cfg.Sources[0].URL)
	cfg.Sources[0].URL = "${CRUISE_SOURCE}"
	cfg.Sources[0].RTSPOutputs[0].Filter = "branch"
	cfg.Filters = []config.Filter{{ID: "branch", DirectorScenes: []config.DirectorScene{
		{ID: "wide", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 320, Height: 180}}},
		{ID: "near", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 90}}},
	}}}
	raw := historyYAML(t, cfg)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	stop := stopHistoryGateway(t, s, raw)
	doc := current(t, s)
	doc.Config.DigitalCruises = []config.DigitalCruise{{Source: "camera", Filter: "branch", Presets: []string{"near", "wide"}, Enabled: true, IntervalSeconds: 60}}
	api(t, s, "save", &doc, http.StatusOK)
	doc = current(t, s)
	if len(doc.Config.DigitalCruises) != 1 || !doc.Config.DigitalCruises[0].Enabled {
		t.Fatal("editor round trip lost cruise")
	}
	check := func(enabled bool) {
		t.Helper()
		status, err := s.gateway.DirectScene(app.DirectorCommand{Source: "camera", Filter: "branch", Action: "status"})
		if err != nil || (status.Cruise != nil) != enabled || enabled && (status.Mode != "cruise" || status.Scene != "near" || status.Cruise.Position != 1) {
			t.Fatalf("unexpected cruise state: %+v %v", status, err)
		}
	}
	check(false)
	api(t, s, "reload", &doc, http.StatusOK)
	check(true)
	stop()
	raw, err := os.ReadFile(s.path)
	if err != nil || !bytes.Contains(raw, []byte("${CRUISE_SOURCE}")) {
		t.Fatal("the saved route lost the camera reference")
	}
	stop = stopHistoryGateway(t, s, raw)
	check(true)
	doc = current(t, s)
	doc.Config.DigitalCruises[0].Enabled = false
	api(t, s, "save", &doc, http.StatusOK)
	doc = current(t, s)
	api(t, s, "reload", &doc, http.StatusOK)
	check(false)
	stop()
	raw, err = os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	stopHistoryGateway(t, s, raw)
	check(false)
}
