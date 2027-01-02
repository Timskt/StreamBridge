//go:build !lite && !liteweb

package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func testAssetVersion(name string, fill byte) config.AssetVersion {
	return config.AssetVersion{File: name, SHA256: strings.Repeat(string(fill), 64)}
}

func TestAssetReplacementPreservesFamilyAndSupportsRollback(t *testing.T) {
	cfg := config.Config{}
	first, second, third := testAssetVersion("clip.mp4", 'a'), testAssetVersion("clip-b.mp4", 'b'), testAssetVersion("clip-c.mp4", 'c')
	ref := second.File
	input := assetReplacementRequest{Mode: "all"}
	if err := input.switchVersion(&cfg, []assetReplacementRef{{field: &ref}}, first, second, assets.Metadata{Kind: "video"}); err != nil {
		t.Fatal(err)
	}
	id := cfg.AssetVersions[0].ID
	if ref != second.File || cfg.AssetVersions[0].Current != second || cfg.AssetVersions[0].Previous[0] != first {
		t.Fatal("first replacement did not retain the family and rollback file")
	}
	if err := input.switchVersion(&cfg, []assetReplacementRef{{field: &ref}}, second, third, assets.Metadata{Kind: "video"}); err != nil {
		t.Fatal(err)
	}
	if cfg.AssetVersions[0].ID != id || len(cfg.AssetVersions[0].Previous) != 2 {
		t.Fatal("successive replacement changed family identity or lost history")
	}
	input.Mode = "rollback"
	ref = third.File
	if err := input.switchVersion(&cfg, []assetReplacementRef{{field: &ref}}, third, second, assets.Metadata{Kind: "video"}); err != nil {
		t.Fatal(err)
	}
	if ref != second.File || cfg.AssetVersions[0].Current != second || !cfg.AssetVersionPinned(third.File) {
		t.Fatal("rollback did not restore the chosen file and retain the displaced version")
	}
}

func TestAssetReplacementSelectedForkAndRejectsInvalidSelection(t *testing.T) {
	refs := []assetReplacementRef{{field: new(string)}, {field: new(string)}}
	input := assetReplacementRequest{Mode: "selected", Selected: []int{1}}
	chosen, err := input.choose(refs)
	if err != nil || len(chosen) != 1 || chosen[0].field != refs[1].field {
		t.Fatal("partial reference selection was not honored")
	}
	for _, selected := range [][]int{{-1}, {2}, {0, 0}, {0, 1}} {
		input.Selected = selected
		if _, err := input.choose(refs); err == nil {
			t.Fatalf("invalid selection accepted: %v", selected)
		}
	}
	cfg := config.Config{}
	old, next := testAssetVersion("shared.mp4", 'a'), testAssetVersion("fork.mp4", 'b')
	a, b := old.File, old.File
	input.Selected = []int{0}
	if err := input.switchVersion(&cfg, []assetReplacementRef{{field: &a}}, old, next, assets.Metadata{Kind: "video"}); err != nil {
		t.Fatal(err)
	}
	if a != next.File || b != old.File || len(cfg.AssetVersions) != 1 || cfg.AssetVersions[0].Current.File != next.File {
		t.Fatal("selected replacement changed an unselected reference")
	}
}

type replacementAPI struct {
	t      *testing.T
	server *Server
}

func (api replacementAPI) post(input assetReplacementRequest, want int, result any) {
	t, s := api.t, api.server
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	s.ServeHTTP(res, assetRequest(s, "/api/assets/replace", http.MethodPost, data))
	if res.Code != want {
		t.Fatalf("%s %s: HTTP %d, expected %d", input.Action, input.Mode, res.Code, want)
	}
	if result != nil {
		if err := json.Unmarshal(res.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
}

func (api replacementAPI) preview(input assetReplacementRequest, count int) assetReplacementRequest {
	t := api.t
	t.Helper()
	var result struct {
		Plan  string
		Count int
	}
	input.Action = "preview"
	api.post(input, http.StatusOK, &result)
	if len(result.Plan) != 64 || result.Count != count {
		t.Fatalf("invalid preview: count=%d, plan length=%d", result.Count, len(result.Plan))
	}
	input.Action, input.Plan = "save", result.Plan
	return input
}

func TestAssetReplacementHTTPSelectiveForkAndRollback(t *testing.T) {
	s := testEditor(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	const original, fork = "shared.png", "fork.png"
	writeAssetTestImage(t, filepath.Join(dir, original))
	writeAssetTestImage(t, filepath.Join(dir, fork))
	raw := []byte(`rtsp_listen: 127.0.0.1:8554
sources:
  - id: camera
    url: rtsp://127.0.0.1:9/synthetic
    rtsp_outputs: [{path: test, filter: main, username: fixture, password: fixture}]
filters:
  - id: main
    director_scenes:
      - id: first
        audio: camera
        layers: [{type: image, file: shared.png}]
      - id: second
        audio: camera
        layers: [{type: image, file: shared.png}]
    scenes:
      - schedule: {time_zone: UTC, days: [mon], start: "09:00", end: "18:00"}
        layers: [{type: image, file: shared.png}]
`)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	api := replacementAPI{t, s}
	deleteAsset := func(file string, status int) {
		t.Helper()
		res := httptest.NewRecorder()
		s.ServeHTTP(res, assetRequest(s, "/api/assets/delete?file="+file, http.MethodPost, nil))
		if res.Code != status {
			t.Fatalf("delete %s: HTTP %d, expected %d: %s", file, res.Code, status, res.Body.String())
		}
	}
	read := func(want ...string) (config.Config, string) {
		t.Helper()
		cfg, revision, err := s.read()
		if err != nil {
			t.Fatal(err)
		}
		f := cfg.Filters[0]
		got := []string{f.DirectorScenes[0].Layers[0].File, f.DirectorScenes[1].Layers[0].File, f.Scenes[0].Layers[0].File}
		if !slices.Equal(got, want) {
			t.Fatalf("references = %v, want %v", got, want)
		}
		return cfg, revision
	}

	initial, revision := read(original, original, original)
	if err := initial.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	var family assetReplacementView
	api.post(assetReplacementRequest{Action: "inspect", File: original, Revision: revision}, http.StatusOK, &family)
	selected := slices.IndexFunc(family.References, func(ref assetReference) bool { return ref.Kind == "director" && ref.Scene == "first" })
	if len(family.References) != 3 || selected == -1 || family.Tracked {
		t.Fatalf("unexpected original reference list: %+v", family)
	}
	input := api.preview(assetReplacementRequest{Revision: revision, File: original, Replacement: fork, Mode: "selected", Selected: []int{selected}}, 1)
	changed := input
	changed.Selected = []int{(selected + 1) % len(family.References)}
	api.post(changed, http.StatusConflict, nil)
	read(original, original, original)
	api.post(input, http.StatusOK, nil)
	cfg, revision := read(fork, original, original)
	if initial.AssetVersionFamily(original) != cfg.AssetVersionFamily(original) || cfg.AssetVersionFamily(original) == cfg.AssetVersionFamily(fork) || !cfg.AssetVersionSuccessor(original, fork) {
		t.Fatal("selective replacement did not retain the original and create a separate version family")
	}
	deleteAsset(original, http.StatusConflict)
	deleteAsset(fork, http.StatusConflict)
	api.post(assetReplacementRequest{Action: "inspect", File: original, Revision: revision}, http.StatusOK, &family)
	if !slices.Equal(family.RetainedBy, []string{fork}) || family.Tracked || len(family.References) != 2 {
		t.Fatalf("expected both saved references and the retaining fork: %+v", family)
	}

	input = api.preview(assetReplacementRequest{Revision: revision, File: fork, Replacement: original, Mode: "rollback"}, 1)
	api.post(input, http.StatusOK, nil)
	cfg, revision = read(original, original, original)
	if len(cfg.AssetVersions) != 1 || !cfg.AssetVersionPinned(fork) {
		t.Fatal("rollback unexpectedly released the separate fork")
	}
	deleteAsset(fork, http.StatusConflict)

	input = api.preview(assetReplacementRequest{Revision: revision, File: fork, Replacement: original, Mode: "release"}, 0)
	api.post(input, http.StatusOK, nil)
	_, revision = read(original, original, original)
	input = api.preview(assetReplacementRequest{Revision: revision, File: fork, Replacement: fork, Mode: "release"}, 0)
	api.post(input, http.StatusOK, nil)
	deleteAsset(fork, http.StatusOK)
	deleteAsset(original, http.StatusConflict)
	if _, err := os.Stat(filepath.Join(dir, fork)); !os.IsNotExist(err) {
		t.Fatalf("fork file still present after cleanup: %v", err)
	}
}
