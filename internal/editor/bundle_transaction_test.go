//go:build !lite && !liteweb && (unix || windows)

package editor

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/assets"
)

const bundleCrashChild = "STREAMBRIDGE_TEST_SOLUTION_BUNDLE_CRASH"

func TestSolutionBundleCrashChild(t *testing.T) {
	cut := os.Getenv(bundleCrashChild)
	if cut == "" {
		return
	}
	fixture := os.Getenv("STREAMBRIDGE_TEST_SOLUTION_BUNDLE_FIXTURE")
	path := filepath.Join(fixture, "gateway.yaml")
	server, err := Listen(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	tx, err := openBundleTransaction(path)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.close()
	if err := tx.begin(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(fixture, "fixture.zip"))
	if err != nil {
		t.Fatal(err)
	}
	writeBundleFixtureFile(t, filepath.Join(fixture, tx.uploadName()), raw)
	bundle, err := readBundleV2(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	if err := tx.useCatalog(catalog, os.Getenv("STREAMBRIDGE_ASSETS"), bundle.Media); err != nil {
		t.Fatal(err)
	}
	stage, err := catalog.StagePortableMedia(t.Context(), tx.journal.Stage, bundle.Media)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()
	if cut != "staging" {
		publishInterruptedBundle(t, cut, server, tx, catalog, stage, bundle)
	}
	writeBundleFixtureFile(t, filepath.Join(fixture, "ready"), []byte("ready"))
	time.Sleep(30 * time.Second)
	t.Fatal("parent did not stop the child")
}

func publishInterruptedBundle(t *testing.T, cut string, server *Server, tx *bundleTransaction, catalog *assets.Catalog, stage *assets.PortableMediaStage, bundle solutionBundleV2) {
	t.Helper()
	plans, err := catalog.PlanPortableMedia(t.Context(), bundle.Media, bundle.Dependencies)
	if err != nil || len(plans) != 2 {
		t.Fatalf("fixture media plan error: %v", err)
	}
	current, err := server.graphStateLocked()
	if err != nil {
		t.Fatal(err)
	}
	merged := planBundleV2Workflows(new(bundleV2Preview), current.Current.Graphs, bundle.Workflows)
	programs, err := compileEditorGraphs(merged)
	if err != nil {
		t.Fatal(err)
	}
	_, workflowData, ok := prepareWorkflowRevision(httptest.NewRecorder(), current, merged, programs, true)
	if !ok {
		t.Fatal("prepare workflow version")
	}
	workflowName := filepath.Base(tx.path) + workflowGraphSuffix
	previous, err := os.ReadFile(tx.path + workflowGraphSuffix)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(tx.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.prepare(bundle, plans, before, previous, workflowData); err != nil {
		t.Fatal(err)
	}
	if cut == "one-link" {
		plans = plans[:1]
	}
	if err := stage.Publish(t.Context(), plans); err != nil {
		t.Fatal(err)
	}
	if cut != "one-link" {
		if err := tx.write(workflowName, workflowData); err != nil {
			t.Fatal(err)
		}
	}
	if cut == "config-rename" || cut == "cleanup" {
		if err := server.save(bundle.ConfigYAML, server.revision(before)); err != nil {
			t.Fatal(err)
		}
	}
	if cut == "cleanup" {
		journal := tx.journal
		journal.CleanupOnly = true
		if err := tx.store(journal); err != nil {
			t.Fatal(err)
		}
		if err := catalog.DiscardPortableStage(journal.Stage, journal.Assets); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSolutionBundleHardExitRecovery(t *testing.T) {
	source := testEditor(t)
	cfg := historyLocalConfig(t)
	_, media := exportBundleV2Fixture(t, source, t.TempDir(), cfg.RTSPListen)
	response := requestBundleV2(t, source, "export?version=2", "", "", []byte(`{"media":["mark.png","unused.png"]}`), http.StatusOK, nil)
	archive := response.Body.Bytes()
	bundle, err := readBundleV2(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, cut, conflict            string
		committed, replace, referenced bool
	}{
		{name: "staging", cut: "staging"},
		{name: "partial-publication", cut: "one-link"},
		{name: "rollback-graph", cut: "graph"},
		{name: "commit-retained", cut: "config-rename", committed: true},
		{name: "finish-cleanup", cut: "cleanup", committed: true},
		{name: "identical-yaml-committed-by-workflow", cut: "graph", committed: true},
		{name: "preserve-identical-external-replacement", cut: "graph", replace: true},
		{name: "preserve-media-already-referenced-by-old-yaml", cut: "graph", referenced: true},
		{name: "preserve-external-yaml-and-its-media", cut: "graph", conflict: "yaml"},
		{name: "preserve-external-workflow", cut: "graph", conflict: "workflow"},
		{name: "changed-asset-root", cut: "graph", conflict: "root"},
		{name: "preserve-foreign-staging-entry", cut: "staging", conflict: "stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, catalogPath := t.TempDir(), t.TempDir()
			t.Setenv("STREAMBRIDGE_ASSETS", catalogPath)
			path := filepath.Join(fixture, "gateway.yaml")
			current := cfg
			current.Branding.LoginLogoFile = "kept.png"
			if tc.referenced {
				current.Branding.LogoFile = "mark.png"
			}
			before := historyYAML(t, current)
			if tc.committed && tc.cut == "graph" {
				before = bundle.ConfigYAML
			}
			writeBundleFixtureFile(t, path, before)
			writeBundleFixtureFile(t, filepath.Join(fixture, "fixture.zip"), archive)
			kept := bundlePNG(t, 200)
			writeBundleFixtureFile(t, filepath.Join(catalogPath, "kept.png"), kept)
			server, err := Listen(path, 0)
			if err != nil {
				t.Fatal(err)
			}
			saveBundleGraph(t, server, "local", 0)
			server.Close()
			graphs := path + workflowGraphSuffix
			previous, err := os.ReadFile(graphs)
			if err != nil {
				t.Fatal(err)
			}
			killBundleChild(t, fixture, path, tc.cut)
			asset := filepath.Join(catalogPath, "mark.png")
			if tc.replace {
				if err := os.Remove(asset); err != nil {
					t.Fatal(err)
				}
				writeBundleFixtureFile(t, asset, media)
			}
			var foreign string
			switch tc.conflict {
			case "yaml":
				current.Branding.LogoFile = "mark.png"
				before = historyYAML(t, current)
				writeBundleFixtureFile(t, path, before)
			case "workflow":
				previous = append(previous, 10)
				writeBundleFixtureFile(t, graphs, previous)
			case "root":
				t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
			case "stage":
				dirs, err := filepath.Glob(filepath.Join(catalogPath, ".bundle-*"))
				if err != nil || len(dirs) != 1 {
					t.Fatalf("expected an interrupted stage: %v", err)
				}
				foreign = filepath.Join(dirs[0], "foreign.png")
				writeBundleFixtureFile(t, foreign, kept)
			}
			recoveryErr := RecoverSolutionBundle(path)
			if tc.conflict != "" {
				if !errors.Is(recoveryErr, errBundleRecovery) {
					t.Fatalf("external change was not surfaced: %v", recoveryErr)
				}
				assertBundleFile(t, path, before)
				if foreign != "" {
					assertBundleFile(t, foreign, kept)
				} else {
					assertBundleFile(t, asset, media)
				}
				if tc.conflict == "workflow" {
					assertBundleFile(t, graphs, previous)
				}
				return
			}
			if recoveryErr != nil || RecoverSolutionBundle(path) != nil {
				t.Fatalf("recover and retry: %v", recoveryErr)
			}
			if tc.committed {
				assertBundleFile(t, path, bundle.ConfigYAML)
				assertRestartedBundleWorkflow(t, path)
			} else {
				assertBundleFile(t, path, before)
				assertBundleFile(t, graphs, previous)
			}
			if tc.replace || tc.committed || tc.referenced {
				assertBundleFile(t, asset, media)
			} else if _, err := os.Stat(asset); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rolled-back media remains: %v", err)
			}
			assertBundleFile(t, filepath.Join(catalogPath, "kept.png"), kept)
			assertBundleTransactionClean(t, fixture, catalogPath)
		})
	}
}

func killBundleChild(t *testing.T, fixture, path, cut string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestSolutionBundleCrashChild$")
	child.Env = append(os.Environ(), bundleCrashChild+"="+cut, "STREAMBRIDGE_TEST_SOLUTION_BUNDLE_FIXTURE="+fixture)
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	deadline := time.Now().Add(8 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(fixture, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = child.Process.Kill()
			_ = child.Wait()
			stopped = true
			t.Fatalf("child did not reach %s: %s", cut, output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := RecoverSolutionBundle(path); !errors.Is(err, errBundleLocked) {
		t.Fatalf("live import did not retain its process lock: %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitErr := child.Wait()
	stopped = true
	if waitErr == nil {
		t.Fatal("child exited without being interrupted")
	}
}

func assertRestartedBundleWorkflow(t *testing.T, path string) {
	t.Helper()
	server, err := Listen(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	state, err := server.graphStateLocked()
	if err != nil || len(state.Current.Graphs) != 2 || state.Current.Graphs[0].Paused || !state.Current.Graphs[1].Paused {
		t.Fatalf("restarted workflow pause state was wrong: %v", err)
	}
}

func assertBundleTransactionClean(t *testing.T, directories ...string) {
	t.Helper()
	for _, directory := range directories {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".bundle-") || strings.Contains(name, bundleTransactionSuffix) && !strings.HasSuffix(name, ".lock") {
				t.Errorf("recovery left transaction file %q", name)
			}
		}
	}
}
