//go:build !lite && !liteweb

package editor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func startVariableStore(t *testing.T, s *Server, cfg config.Config) func() {
	t.Helper()
	closeDisk := s.configureVariablePersistence(cfg.PersistVariables())
	t.Cleanup(closeDisk)
	return closeDisk
}

func TestVariablesPersistenceRestartAndFailedCommit(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "1")
	first := testEditor(t)
	stop := startVariableStore(t, first, config.Config{})
	store, err := first.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	live, err := store.Increment(variablePrincipal, variableNamespace, "live", 9007199254740993, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	path := first.path + config.VariableSnapshotSuffix
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	snapshot, err := readVariableSnapshot(root, filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Revision++
	snapshot.Values = append(snapshot.Values, automation.VariableSnapshotEntry{Namespace: variableNamespace, Key: "expired", Variable: automation.Variable{
		VariableValue: live.VariableValue, Revision: snapshot.Revision, ExpiresAt: time.Now().Add(-time.Second),
	}})
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicPrivateWrite(path, data); err != nil {
		t.Fatal(err)
	}
	second, err := Listen(first.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { second.Close() })
	startVariableStore(t, second, config.Config{})
	restored, err := second.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	current, found, err := restored.Get(variablePrincipal, variableNamespace, "live")
	if err != nil || !found || current.Revision != live.Revision || string(current.JSON) != string(live.JSON) || current.ExpiresAt.Sub(live.ExpiresAt) > time.Microsecond || live.ExpiresAt.Sub(current.ExpiresAt) > time.Microsecond {
		t.Fatalf("restart restore mismatch: liveRev=%d restoredRev=%d liveJSON=%s restoredJSON=%s liveExpiry=%s restoredExpiry=%s found=%v err=%v", live.Revision, current.Revision, live.JSON, current.JSON, live.ExpiresAt, current.ExpiresAt, found, err)
	}
	_, found, err = restored.Get(variablePrincipal, variableNamespace, "expired")
	if err != nil || found {
		t.Fatal("restart restored an expired variable")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Increment(variablePrincipal, variableNamespace, "live", 1, time.Minute); !errors.Is(err, errVariablePersistence) {
		t.Fatalf("write against blocked destination returned %v", err)
	}
	if deleted, err := restored.Delete(variablePrincipal, variableNamespace, "live"); deleted || !errors.Is(err, errVariablePersistence) {
		t.Fatalf("delete against blocked destination returned %v, %v", deleted, err)
	}
	current, found, err = restored.Get(variablePrincipal, variableNamespace, "live")
	if err != nil || !found || current.Revision != live.Revision || string(current.JSON) != string(live.JSON) || current.ExpiresAt.Sub(live.ExpiresAt) > time.Microsecond || live.ExpiresAt.Sub(current.ExpiresAt) > time.Microsecond {
		t.Fatal("failed persistence changed the live value")
	}
	changes, err := restored.History(variablePrincipal, variableNamespace, 0)
	if err != nil || len(changes) != 0 {
		t.Fatal("restore or failed persistence produced history")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	next, err := restored.Increment(variablePrincipal, variableNamespace, "live", 1, time.Minute)
	if err != nil || next.Revision != snapshot.Revision+1 || string(next.JSON) != "9007199254740994" {
		t.Fatalf("successful retry did not resume exact revision and value: %d, %s, %v", next.Revision, next.JSON, err)
	}
}

func TestVariablesPersistenceDisabledCreatesNoFile(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "")
	s := testEditor(t)
	startVariableStore(t, s, config.Config{})
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Increment(variablePrincipal, variableNamespace, "count", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, path := range config.VariableSnapshotPaths(s.path) {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("default store created a sidecar: %v", err)
		}
	}
}

func TestVariablesPersistenceOwnershipAndDisable(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "1")
	first := testEditor(t)
	stop := startVariableStore(t, first, config.Config{})
	store, err := first.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Increment(variablePrincipal, variableNamespace, "transient", 1, time.Hour); err != nil {
		t.Fatal(err)
	}
	other := func() *Server {
		t.Helper()
		s, err := Listen(first.path, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	for _, enabled := range []bool{true, false} {
		s := other()
		startVariableStore(t, s, config.Config{VariablePersistence: &enabled})
		if _, err := s.variableStoreForEditor(); !errors.Is(err, errVariablePersistence) {
			t.Fatal("concurrent gateway accessed the variable store", err)
		}
	}
	standalone := other()
	memory, err := standalone.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := memory.Get(variablePrincipal, variableNamespace, "transient"); found || err != nil {
		t.Fatal("standalone editor opened the running gateway snapshot", err)
	}
	paths := config.VariableSnapshotPaths(first.path)
	if _, err := os.Stat(paths[0]); err != nil {
		t.Fatal("another instance removed an active snapshot", err)
	}
	stop()
	if _, err := store.Increment(variablePrincipal, variableNamespace, "transient", 1, time.Hour); !errors.Is(err, errVariablePersistence) {
		t.Fatal("closed store still wrote to disk", err)
	}
	if err := os.WriteFile(paths[2], []byte("crashed write"), 0600); err != nil {
		t.Fatal(err)
	}
	disabled := other()
	explicitOff := false
	startVariableStore(t, disabled, config.Config{VariablePersistence: &explicitOff})
	if disabled.variablePersistenceState() != "memory" {
		t.Fatal("explicit false did not override the legacy environment variable")
	}
	for _, path := range []string{paths[0], paths[2]} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("disabled startup left variable data behind", err)
		}
	}
	enabled := other()
	startVariableStore(t, enabled, config.Config{})
	fresh, err := enabled.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := fresh.Get(variablePrincipal, variableNamespace, "transient"); found || err != nil {
		t.Fatal("re-enabling persistence restored a disabled variable", err)
	}
}

func TestVariablesPersistenceRejectsInvalidSnapshot(t *testing.T) {
	for _, kind := range []string{"invalid JSON", "invalid history policy", "symlink", "hardlink", "directory", "oversized", "public"} {
		t.Run(kind, func(t *testing.T) {
			s := testEditor(t)
			path := s.path + config.VariableSnapshotSuffix
			other := path + ".fixture"
			if err := os.WriteFile(other, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "symlink":
				if err := os.Symlink(other, path); err != nil {
					t.Skip(err)
				}
			case "hardlink":
				if err := os.Link(other, path); err != nil {
					t.Skip(err)
				}
			case "directory":
				err = os.Mkdir(path, 0700)
			case "oversized":
				err = os.WriteFile(path, make([]byte, variableSnapshotLimit+1), 0600)
			case "public":
				if runtime.GOOS == "windows" {
					t.Skip("Windows storage uses inherited directory ACLs")
				}
				err = os.WriteFile(path, []byte("{}"), 0644)
			case "invalid history policy":
				err = os.WriteFile(path, []byte(`{"revision":1,"values":null,"history_namespaces":["unlisted"]}`), 0600)
			default:
				err = os.WriteFile(path, []byte("invalid"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			enabled := true
			stop := startVariableStore(t, s, config.Config{VariablePersistence: &enabled})
			if _, err := s.variableStoreForEditor(); !errors.Is(err, errVariablePersistence) {
				t.Fatal("invalid snapshot accepted", err)
			}
			stop()
			s.configureVariablePersistence(false)()
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("startup altered invalid data", err)
			}
		})
	}
}

func TestVariablesHistoryPolicyRequiresPersistentOwnerAndWakesObservation(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "1")
	s := testEditor(t)
	const endpoint = "/api/variables"
	const enable = `{"operation":"history_persistence","namespace":"business","enabled":true}`
	const disable = `{"operation":"history_persistence","namespace":"business","enabled":false}`
	if r := variableResponse(t, s, http.MethodPost, endpoint, enable); r.Code != http.StatusConflict {
		t.Fatalf("memory-only policy: HTTP %d", r.Code)
	}
	stop := startVariableStore(t, s, config.Config{})
	const business = endpoint + "?view=changes&namespace=business"
	const camera = endpoint + "?view=changes&namespace=camera"
	type page struct {
		Epoch      string               `json:"epoch"`
		Cursor     string               `json:"cursor"`
		Persistent *bool                `json:"history_persistent"`
		Changes    []variableChangeView `json:"changes"`
	}
	read := func(r *httptest.ResponseRecorder, enabled bool) page {
		t.Helper()
		var result page
		if err := json.Unmarshal(r.Body.Bytes(), &result); r.Code != http.StatusOK || err != nil || result.Persistent == nil || *result.Persistent != enabled || len(result.Changes) != 0 {
			t.Fatalf("unexpected observation reply: %d, %+v, %v", r.Code, result, err)
		}
		return result
	}
	initial := read(variableResponse(t, s, http.MethodGet, business, ""), false)
	for _, path := range []string{business, endpoint + "?view=namespaces", endpoint + "?view=history&namespace=business"} {
		r := httptest.NewRecorder()
		s.variableAPI(r, variableRequest(s, http.MethodGet, path, ""), &monitorAccount{Read: []string{"business:temperature"}})
		if r.Code != http.StatusForbidden {
			t.Fatalf("integration could enumerate variables or history: HTTP %d", r.Code)
		}
	}
	r := httptest.NewRecorder()
	s.variableAPI(r, variableRequest(s, http.MethodPost, endpoint, enable), &monitorAccount{Write: []string{"business:temperature"}})
	if r.Code != http.StatusForbidden {
		t.Fatalf("integration changed history policy: HTTP %d", r.Code)
	}
	for _, body := range []string{
		`{"operation":"history_persistence","namespace":"business"}`,
		`{"operation":"history_persistence","enabled":true}`,
		`{"operation":"history_persistence","namespace":"business","enabled":false,"key":"temperature"}`,
	} {
		if r := variableResponse(t, s, http.MethodPost, endpoint, body); r.Code != http.StatusBadRequest {
			t.Fatalf("malformed policy: HTTP %d", r.Code)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wait := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRecorder()
		s.ServeHTTP(r, variableRequest(s, http.MethodGet, business+"&wait=1&epoch="+url.QueryEscape(initial.Epoch)+"&after="+initial.Cursor, "").WithContext(ctx))
		wait <- r
	}()
	deadline := time.Now().Add(time.Second)
	for len(variableObservationSlots) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(variableObservationSlots) == 0 {
		t.Fatal("policy test did not start a blocked observation")
	}
	if r := variableResponse(t, s, http.MethodPost, endpoint, enable); r.Code != http.StatusOK {
		t.Fatalf("opt-in: HTTP %d", r.Code)
	}
	select {
	case r := <-wait:
		batch := read(r, true)
		if initial.Epoch != batch.Epoch || initial.Cursor != batch.Cursor {
			t.Fatal("policy-only change modified the observation cursor")
		}
	case <-time.After(time.Second):
		t.Fatal("policy-only change did not wake the HTTP reader")
	}
	read(variableResponse(t, s, http.MethodGet, camera, ""), false)
	// A client paused between two requests missed the wake. Its previous
	// policy must cause an immediate readback despite an unchanged cursor.
	resume := business + "&wait=1&epoch=" + url.QueryEscape(initial.Epoch) + "&after=" + initial.Cursor + "&history_persistent="
	paused, stopPaused := context.WithTimeout(context.Background(), time.Second)
	defer stopPaused()
	reply := httptest.NewRecorder()
	s.ServeHTTP(reply, variableRequest(s, http.MethodGet, resume+"false", "").WithContext(paused))
	read(reply, true)
	for _, path := range []string{resume + "invalid", resume, business + "&history_persistent=false"} {
		if result := variableResponse(t, s, http.MethodGet, path, ""); result.Code != http.StatusBadRequest {
			t.Fatalf("invalid history policy cursor: HTTP %d", result.Code)
		}
	}
	path := s.path + config.VariableSnapshotSuffix
	data, err := os.ReadFile(path)
	var onDisk automation.VariableSnapshot
	if err != nil || json.Unmarshal(data, &onDisk) != nil || len(onDisk.HistoryNamespaces) != 1 || onDisk.HistoryNamespaces[0] != "business" || onDisk.Revision != 0 {
		t.Fatalf("did not commit a private settings-only snapshot: %v", err)
	}
	stop()
	second, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { second.Close() })
	startVariableStore(t, second, config.Config{})
	read(variableResponse(t, second, http.MethodGet, business, ""), true)
	if r := variableResponse(t, second, http.MethodPost, endpoint, disable); r.Code != http.StatusOK {
		t.Fatalf("opt-out: HTTP %d", r.Code)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("last opt-out retained an empty settings snapshot", err)
	}
}

// Compare one counter write with a full 128-entry transient ring. Persistent
// modes include the real private file sync and replacement on the test volume.
func BenchmarkVariableSnapshotIncrement(b *testing.B) {
	for _, mode := range []string{"memory", "live", "live-and-history"} {
		b.Run(mode, func(b *testing.B) {
			s := &Server{path: filepath.Join(b.TempDir(), "test.yaml")}
			b.Cleanup(s.configureVariablePersistence(mode != "memory"))
			store, err := s.variableStoreForEditor()
			if err != nil {
				b.Fatal(err)
			}
			if mode == "live-and-history" {
				if err := store.SetHistoryPersistence(variablePrincipal, "business", true); err != nil {
					b.Fatal(err)
				}
			}
			increment := func() {
				if _, err := store.Increment(variablePrincipal, "business", "count", 1, time.Hour); err != nil {
					b.Fatal(err)
				}
			}
			_, limits := store.Scopes(variablePrincipal)
			for range limits.HistoryEntries {
				increment()
			}
			b.ReportAllocs()
			for b.Loop() {
				increment()
			}
		})
	}
}
