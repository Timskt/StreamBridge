package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"streambridge/internal/config"
)

func TestUpdateVariableOverlayWritesBoundJSONAssetWithoutChangingIntegerPrecision(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	if err := os.WriteFile(filepath.Join(dir, "temperature.json"), []byte("{\"value\":0}"), 0600); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{cfg: &config.Config{Filters: []config.Filter{{ID: "camera-main", Layers: []config.FilterLayer{{
		Type: "text", File: "temperature.json", Data: &config.OverlayData{Field: "value", Variable: "web:temperature"},
	}}}}}}
	updated, err := g.UpdateVariableOverlay("web", "temperature", json.RawMessage("9007199254740993"))
	if err != nil || updated != 1 {
		t.Fatalf("overlay update returned %d, %v", updated, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "temperature.json"))
	if err != nil || string(data) != "{\"value\":9007199254740993}" {
		t.Fatalf("bound value changed precision: %s, %v", data, err)
	}
	updated, err = g.UpdateVariableOverlay("web", "unbound", json.RawMessage("\"safe\""))
	if err != nil || updated != 0 {
		t.Fatalf("unbound variable returned %d, %v", updated, err)
	}
}

func TestUpdateOverlayUsesOnlyConfiguredPrivateAssets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	if err := os.WriteFile(filepath.Join(dir, "state.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{cfg: &config.Config{Filters: []config.Filter{{ID: "camera-main", Layers: []config.FilterLayer{{Type: "text", File: "state.txt"}}}}}}
	if err := g.UpdateOverlay("camera-main", "state.txt", []byte("new 状态")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "state.txt"))
	if err != nil || string(data) != "new 状态" {
		t.Fatal("did not update the configured asset")
	}
	for _, tc := range []struct{ filter, name, text string }{
		{"camera-main", "missing.txt", "x"},
		{"camera-main", "state.txt", strings.Repeat("x", 1025)},
		{"camera-main", "../escape.txt", "x"},
		{"other", "state.txt", "x"},
	} {
		if err := g.UpdateOverlay(tc.filter, tc.name, []byte(tc.text)); err == nil {
			t.Fatal("accepted an unconfigured or oversized asset")
		}
	}
}

func TestOverlayBindingSurvivesCompetingWritersAndFailedDestinations(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	if err := os.Mkdir(filepath.Join(dir, "blocked.json"), 0700); err != nil {
		t.Fatal(err)
	}
	bound := &config.OverlayData{Field: "value", Variable: "camera:count"}
	g := &Gateway{cfg: &config.Config{Filters: []config.Filter{
		{ID: "plain", Layers: []config.FilterLayer{{Type: "text", File: "count.json"}}},
		{ID: "bound", Layers: []config.FilterLayer{
			{Type: "text", File: "blocked.json", Data: bound},
			{Type: "text", File: "count.json", Data: bound},
		}},
	}}}
	updated, err := g.UpdateVariableOverlay("camera", "count", json.RawMessage("12"))
	if err == nil || updated != 1 {
		t.Fatalf("partial update: %d files, err=%v", updated, err)
	}
	for _, id := range []string{"plain", "bound"} {
		if err := g.UpdateOverlay(id, "count.json", []byte(`{"value":0}`)); err == nil {
			t.Errorf("accepted direct write to variable asset via %q", id)
		}
	}
	bound.Variable = "business:count"
	if err := g.updateOverlay("bound", "count.json", "camera:count", []byte(`{"value":13}`)); err == nil {
		t.Fatal("accepted an update for the retired binding")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "count.json")); err != nil || string(data) != `{"value":12}` {
		t.Fatalf("unexpected variable asset: %q, %v", data, err)
	}
}

func TestUpdateOverlayRejectsSymlinkDestination(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(outside, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "state.txt")); err != nil {
		t.Skip("symlink unavailable")
	}
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	g := &Gateway{cfg: &config.Config{Filters: []config.Filter{{ID: "camera-main", Layers: []config.FilterLayer{{Type: "text", File: "state.txt"}}}}}}
	if err := g.UpdateOverlay("camera-main", "state.txt", []byte("changed")); err == nil {
		t.Fatal("accepted a symlink")
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "safe" {
		t.Fatal("symlink target changed")
	}
}
