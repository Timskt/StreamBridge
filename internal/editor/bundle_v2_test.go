//go:build !lite && !liteweb

package editor

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"streambridge/internal/config"
)

func bundlePNG(t *testing.T, red uint8) []byte {
	t.Helper()
	var encoded bytes.Buffer
	picture := image.NewRGBA(image.Rect(0, 0, 16, 16))
	picture.SetRGBA(1, 1, color.RGBA{R: red, A: 255})
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func requestBundleV2(t *testing.T, server *Server, route, revision, plan string, data []byte, status int, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	request := localRequest(server, "/api/bundle/"+route, data)
	request.Header.Set("X-Config-Revision", revision)
	request.Header.Set("X-Bundle-Plan", plan)
	if request.URL.Path == "/api/bundle/import" {
		request.Header.Set("Content-Type", "application/zip")
	}
	if edit != nil {
		edit(request)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("bundle operation returned %d, want %d: %s", response.Code, status, response.Body.String())
	}
	return response
}

func previewBundleV2(t *testing.T, server *Server, revision string, data []byte) bundleV2Preview {
	t.Helper()
	response := requestBundleV2(t, server, "import?version=2&mode=preview", revision, "", data, http.StatusOK, nil)
	var result bundleV2Preview
	if json.Unmarshal(response.Body.Bytes(), &result) != nil {
		t.Fatal("could not decode preflight")
	}
	return result
}

func saveBundleGraph(t *testing.T, s *Server, id string, revision uint64) {
	t.Helper()
	graph, err := parseWorkflowYAML(workflowYAMLExample)
	if err != nil {
		t.Fatal(err)
	}
	graph.ID, graph.Paused = id, false
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, http.StatusOK)
}

func exportBundleV2Fixture(t *testing.T, s *Server, directory string, listening string) ([]byte, []byte) {
	t.Helper()
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	cfg := historyLocalConfig(t)
	cfg.RTSPListen = listening
	cfg.Branding.LogoFile = "mark.png"
	cfg.Sources[0].ONVIF = config.ONVIFConfig{Endpoint: "http://ptz-should-not-transfer.invalid/onvif", Username: "synthetic-user", Password: "synthetic-ptz-password", ProfileToken: "synthetic-device-profile", WebControl: true}
	writeBundleFixtureFile(t, s.path, historyYAML(t, cfg))
	first := bundlePNG(t, 80)
	writeBundleFixtureFile(t, filepath.Join(directory, "mark.png"), first)
	writeBundleFixtureFile(t, filepath.Join(directory, "unused.png"), bundlePNG(t, 90))
	saveBundleGraph(t, s, "imported", 0)
	archive := requestBundleV2(t, s, "export?version=2", "", "", []byte(`{"media":["mark.png"]}`), http.StatusOK, nil)
	if archive.Header().Get("Cache-Control") != "no-store" || archive.Header().Get("Content-Type") != "application/zip" {
		t.Fatal("missing bundle response headers")
	}
	data := archive.Body.Bytes()
	for _, private := range []string{"ptz-should-not-transfer", "synthetic-ptz-password", "synthetic-password", "synthetic-device-profile", "unused.png"} {
		if bytes.Contains(data, []byte(private)) {
			t.Fatal("ZIP included a non-portable field or unselected asset")
		}
	}
	parsed, err := readBundleV2(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(parsed.Media) != 1 || parsed.Media[0].Hash != sha256.Sum256(first) || len(parsed.Workflows) != 1 ||
		parsed.Workflows[0].ID != "imported" || !parsed.Workflows[0].Paused || s.workflowGraphs.Current.Graphs[0].Paused {
		t.Fatalf("unexpected portable archive or source mutation, error=%v", err)
	}
	return data, first
}

func writeBundleFixtureFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func assertBundleFile(t *testing.T, path string, expect []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, expect) {
		t.Fatalf("unexpected bytes or read error for %s, error=%v", filepath.Base(path), err)
	}
}

func TestSolutionBundleV2PreflightCommitAndApplyLive(t *testing.T) {
	source, destination := testEditor(t), testEditor(t)
	cfg := historyLocalConfig(t)
	cfg.Sources[0].URL = "${CAMERA_1_RTSP_URL}"
	cfg.Sources[0].RTSPOutputs[0].Username = "${CAMERA_1_OUTPUT_1_USERNAME}"
	cfg.Sources[0].RTSPOutputs[0].Password = "${CAMERA_1_OUTPUT_1_PASSWORD}"
	t.Setenv("CAMERA_1_RTSP_URL", "rtsp://127.0.0.1:1/input")
	t.Setenv("CAMERA_1_OUTPUT_1_USERNAME", "local-test")
	t.Setenv("CAMERA_1_OUTPUT_1_PASSWORD", "local-fake-password")
	archive, media := exportBundleV2Fixture(t, source, t.TempDir(), cfg.RTSPListen)
	local := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", local)
	before := historyYAML(t, cfg)
	writeBundleFixtureFile(t, destination.path, before)
	stop := stopHistoryGateway(t, destination, before)
	defer stop()
	saveBundleGraph(t, destination, "local", 0)
	graphPath := destination.path + workflowGraphSuffix
	beforeGraphs, err := os.ReadFile(graphPath)
	if err != nil {
		t.Fatal(err)
	}
	revision := destination.revision(before)
	requestBundleV2(t, destination, "import?version=2&mode=preview", revision, "", archive, http.StatusForbidden, func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") })
	plan := previewBundleV2(t, destination, revision, archive)
	if plan.Blocked || len(plan.Plan) != 64 || plan.Application != "pending" || !slices.Equal(plan.AddedWorkflows, []string{"imported"}) || len(plan.Media) != 1 || plan.Media[0].Status != "add" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	assertBundleFile(t, destination.path, before)
	assertBundleFile(t, graphPath, beforeGraphs)
	if entries, err := os.ReadDir(local); err != nil || len(entries) != 0 {
		t.Fatal("preflight touched the catalog")
	}
	requestBundleV2(t, destination, "import?version=2&mode=save", revision, "", archive, http.StatusConflict, nil)
	saveBundleGraph(t, destination, "concurrent", 1)
	requestBundleV2(t, destination, "import?version=2&mode=save", revision, plan.Plan, archive, http.StatusConflict, nil)
	plan = previewBundleV2(t, destination, revision, archive)
	mediaPath := filepath.Join(local, "mark.png")
	collision := bundlePNG(t, 100)
	writeBundleFixtureFile(t, mediaPath, collision)
	blocked := previewBundleV2(t, destination, revision, archive)
	if !blocked.Blocked || blocked.Media[0].Status != "conflict" || blocked.Plan != "" {
		t.Fatalf("local collision did not block: %+v", blocked)
	}
	requestBundleV2(t, destination, "import?version=2&mode=save", revision, plan.Plan, archive, http.StatusConflict, nil)
	assertBundleFile(t, mediaPath, collision)
	if err := os.Remove(mediaPath); err != nil {
		t.Fatal(err)
	}
	response := requestBundleV2(t, destination, "import?version=2&mode=save", revision, plan.Plan, archive, http.StatusOK, nil)
	var saved document
	if json.Unmarshal(response.Body.Bytes(), &saved) != nil || saved.Application != "pending" {
		t.Fatal("successful commit did not report pending application")
	}
	assertBundleFile(t, mediaPath, media)
	persisted, err := os.ReadFile(destination.path)
	if err != nil || !bytes.Contains(persisted, []byte("${CAMERA_1_OUTPUT_1_PASSWORD}")) || bytes.Contains(persisted, []byte("local-fake-password")) {
		t.Fatal("commit did not preserve environment reference")
	}
	if graphs := destination.workflowGraphs.Current.Graphs; len(graphs) != 3 || graphs[0].Paused || graphs[1].Paused || !graphs[2].Paused {
		t.Fatal("local or portable workflow pause state changed unexpectedly")
	}
	if running, _ := destination.gateway.ConfigSnapshot(); running.Branding.LogoFile != "" {
		t.Fatal("save changed running configuration before apply")
	}
	api(t, destination, "reload", &document{Revision: saved.Revision}, http.StatusOK)
	if running, _ := destination.gateway.ConfigSnapshot(); running.Branding.LogoFile != "mark.png" {
		t.Fatal("apply did not attach imported media")
	}
	again := previewBundleV2(t, destination, saved.Revision, archive)
	if again.Blocked || !slices.Equal(again.ReusedWorkflows, []string{"imported"}) || again.Media[0].Status != "reuse" {
		t.Fatalf("repeat import did not reuse same content: %+v", again)
	}
	if entries, err := os.ReadDir(local); err != nil || len(entries) != 1 {
		t.Fatal("save or reopen left temporary files")
	}
}

func TestSolutionBundleV2FailedConfigSaveRollsBackAssetsAndGraphs(t *testing.T) {
	source, destination := testEditor(t), testEditor(t)
	cfg := historyLocalConfig(t)
	archive, _ := exportBundleV2Fixture(t, source, t.TempDir(), cfg.RTSPListen)
	local := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", local)
	before := historyYAML(t, cfg)
	writeBundleFixtureFile(t, destination.path, before)
	saveBundleGraph(t, destination, "local", 0)
	graphs := destination.path + workflowGraphSuffix
	prior, err := os.ReadFile(graphs)
	if err != nil {
		t.Fatal(err)
	}
	revision := destination.revision(before)
	plan := previewBundleV2(t, destination, revision, archive)
	// History must be persisted before replacing YAML. Block that rename after
	// validation so this specifically exercises rollback after media and graph writes.
	if err := os.Mkdir(destination.historyPath(), 0700); err != nil {
		t.Fatal(err)
	}
	requestBundleV2(t, destination, "import?version=2&mode=save", revision, plan.Plan, archive, http.StatusInternalServerError, nil)
	assertBundleFile(t, destination.path, before)
	assertBundleFile(t, graphs, prior)
	if entries, err := os.ReadDir(local); err != nil || len(entries) != 0 || destination.workflowGraphs.Current.Revision != 1 {
		t.Fatal("failed config save exposed staged assets or workflows")
	}
}

func TestSolutionBundleV2RejectsManifestAndCredentialFields(t *testing.T) {
	source := testEditor(t)
	archive, _ := exportBundleV2Fixture(t, source, t.TempDir(), historyLocalConfig(t).RTSPListen)
	contents := bytes.Replace(archive, []byte(bundleV2Format), []byte("streambridge-fake-format"), 1)
	for _, broken := range [][]byte{contents, archive[:len(archive)-10], bundleFixture(t, [2]string{"../test.png", "bad"})} {
		if _, err := readBundleV2(bytes.NewReader(broken), int64(len(broken))); err == nil {
			t.Fatal("accepted a corrupt, truncated or unsafe ZIP")
		}
	}
	zipReader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil || len(zipReader.File) != 4 {
		t.Fatal("expected four archive entries")
	}
	if !bundleHasEmbeddedSecret([]byte(`{ "set": "https://media.invalid/cam?sig=synthetic-credential" }`)) {
		t.Fatal("signed URL inside workflow value was accepted")
	}
	if !workflowValueContainsSecret(json.RawMessage(`{"value":{"api_key":"synthetic-fixture"}}`)) ||
		workflowValueContainsSecret(json.RawMessage(`{"value":"C:\\中文\\示例"}`)) {
		t.Fatal("workflow secret scan mishandled structured values")
	}
}

func TestSolutionBundleV2KeepsHostAutomationPolicies(t *testing.T) {
	source, destination := testEditor(t), testEditor(t)
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	cfg := historyLocalConfig(t)
	sourcePersistence, targetPersistence := false, true
	cfg.VariablePersistence = &sourcePersistence
	cfg.WorkflowSetFile = "source-workflow-set.yaml"
	presets := []config.DigitalPreset{{ID: "entrance", Name: "入口", X: 32, Width: 320, Height: 180}}
	cfg.DigitalPresets = presets
	writeBundleFixtureFile(t, source.path, historyYAML(t, cfg))
	archive := requestBundleV2(t, source, "export?version=2", "", "", []byte("{}"), http.StatusOK, nil).Body.Bytes()
	parsed, err := readBundleV2(bytes.NewReader(archive), int64(len(archive)))
	if err != nil || parsed.Config.WorkflowSetFile != "" || parsed.Config.VariablePersistence != nil {
		t.Fatalf("host workflow path survived portable export: %v", err)
	}
	files, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files.File {
		if file.Name != bundleV2Config {
			continue
		}
		data, err := readBundleV2Entry(file, maxConfigTemplateBytes)
		if err != nil || bytes.Contains(data, []byte("source-workflow-set.yaml")) || bytes.Contains(data, []byte("variable_persistence")) {
			t.Fatalf("host automation policy was included in raw ZIP content: %v", err)
		}
	}
	cfg.WorkflowSetFile = "target-workflow-set.yaml"
	cfg.DigitalPresets = nil
	cfg.VariablePersistence = &targetPersistence
	before := historyYAML(t, cfg)
	writeBundleFixtureFile(t, destination.path, before)
	revision := destination.revision(before)
	plan := previewBundleV2(t, destination, revision, archive)
	if plan.Blocked || plan.Plan == "" {
		t.Fatal("portable configuration with a target-only workflow declaration did not pass preflight")
	}
	requestBundleV2(t, destination, "import?version=2&mode=save", revision, plan.Plan, archive, http.StatusOK, nil)
	after, _, err := destination.read()
	if err != nil || after.WorkflowSetFile != cfg.WorkflowSetFile || after.VariablePersistence == nil || !*after.VariablePersistence {
		t.Fatalf("target host automation policy was changed: %v", err)
	}
	if !slices.Equal(after.DigitalPresets, presets) {
		t.Fatal("the portable crop library did not survive bundle import")
	}
}
