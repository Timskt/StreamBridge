//go:build !lite && !liteweb

package editor

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func TestAssetOptimizationCleanupLivePlayback(t *testing.T) {
	f := newLiveAssetFixture(t)
	s := f.api.server
	const source, next, route = "source.mp4", "new.mp4", "first"
	f.clip(source, "red")
	f.clip(next, "blue")
	copy := createCleanupCopy(t, s)
	old := copy.File
	preflight := previewCleanup(t, s, old)
	if preflight.Status != "verified" || preflight.Proof == "" {
		t.Fatal("missing cleanup preflight before protection")
	}
	manual := config.AppearanceRule{ID: "clip", Mode: "manual", Playback: "once"}
	f.addRoute(config.Filter{ID: route, DirectorScenes: []config.DirectorScene{{ID: "insert", Audio: "camera", Layers: []config.FilterLayer{
		{Type: "video", FullFrame: true, File: old, Appearance: &manual},
		{Type: "mask", Width: 24, Height: 24},
	}}}})
	f.start()
	reader := startMotionReader(t, f.port, route)
	change := f.api.preview(assetReplacementRequest{Revision: f.revision(), File: old, Replacement: next, Mode: "all"}, 1)
	waitAssetLive(t, "initial camera frames missing", 5*time.Second, func() bool { return reader.count() >= 8 })
	f.director(route, "trigger")
	baseline := reader.count()
	waitAssetLive(t, "the old clip did not begin sending frames", 4*time.Second, func() bool { return reader.count() >= baseline+8 })
	f.save(change)
	publishedAt := time.Now()
	f.requireFiles(next)
	first := previewCleanup(t, s, old)
	if first.Status != "protected" || !slices.Equal(first.Protection, []string{"active", "version", "history"}) {
		t.Fatalf("expected live, version and configuration-history protection, got %v", first.Protection)
	}
	f.api.post(assetReplacementRequest{Action: "preview", Revision: f.revision(), File: next, Replacement: old, Mode: "release"}, http.StatusUnprocessableEntity, nil)

	// Model an operator pruning the YAML retention entry and ordinary expiry
	// of the bounded configuration history while the first insertion plays.
	cfg, revision, err := s.read()
	if err != nil || len(cfg.AssetVersions) != 1 {
		t.Fatal("missing version after replacing the old file", err)
	}
	cfg.AssetVersions[0].Previous = nil
	raw := historyYAML(t, cfg)
	if err := s.save(raw, revision); err != nil {
		t.Fatal(err)
	}
	if err := s.gateway.Reload(raw); err != nil {
		t.Fatal(err)
	}
	s.historyMu.Lock()
	for i := range 8 {
		s.remember(strconv.Itoa(i), raw)
	}
	s.historyMu.Unlock()
	if p := previewCleanup(t, s, old); p.Status != "protected" || !slices.Equal(p.Protection, []string{"active"}) {
		t.Fatalf("expected only the in-flight reference to protect the old file, got %v", p.Protection)
	}
	var bill cleanupBill
	cleanupPost(t, s, inspectCleanupBody, http.StatusOK, &bill)
	if bill.Protected != (cleanupTotals{1, copy.SizeBytes}) || bill.Candidates.Entries != 0 {
		t.Fatal("the active copy was counted as reclaimable")
	}
	var refused struct{ Code string }
	cleanupPost(t, s, preflight.deleteBody(), http.StatusConflict, &refused)
	if refused.Code != "asset_in_use" {
		t.Fatal("delete did not refuse the in-flight file")
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	_, fileRevision, err := catalog.OptimizedFingerprint(t.Context(), old)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the last check as well, independently of the initial snapshot.
	if err := s.removeVerifiedCopy(t.Context(), catalog, old, f.revision(), fileRevision); !errors.Is(err, assets.ErrInUse) {
		t.Fatalf("final delete gate did not preserve the active file: %v", err)
	}

	waitAssetLive(t, "old clip did not finish and unpin the file", 7*time.Second, func() bool {
		return f.director(route, "").Reason == "playback_ended" && !slices.Contains(s.gateway.ActiveAssetFiles(), old)
	})
	baseline = reader.count()
	waitAssetLive(t, "camera video did not resume after the old clip", 4*time.Second, func() bool { return reader.count() >= baseline+10 })
	plan := previewCleanup(t, s, old)
	if plan.Status != "verified" || plan.Proof == "" {
		t.Fatal("old file was not reclaimable after EOF")
	}
	f.director(route, "trigger")
	baseline = reader.count()
	cleanupPost(t, s, plan.deleteBody(), http.StatusOK, nil)
	waitAssetLive(t, "new clip did not send enough frames after cleanup", 5*time.Second, func() bool { return reader.count() >= baseline+24 })
	if _, err := os.Stat(filepath.Join(f.dir, old)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old optimized copy remains after confirmed cleanup")
	}
	for _, file := range []string{source, next} {
		if _, err := os.Stat(filepath.Join(f.dir, file)); err != nil {
			t.Fatal("cleanup affected another file", err)
		}
	}
	assertAssetPixels(t, "optimized cleanup", reader, publishedAt, false)
	f.requireRetired(reader)
}
