package editor

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"streambridge/internal/automation"
)

func TestVariablesPersistenceRestartAndFailedCommit(t *testing.T) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "1")
	first := testEditor(t)
	store, err := first.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	live, err := store.Increment(variablePrincipal, variableNamespace, "live", 9007199254740993, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	path := first.path + variableSnapshotSuffix
	snapshot, err := readVariableSnapshot(path)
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
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Increment(variablePrincipal, variableNamespace, "count", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path + variableSnapshotSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default store created a snapshot: %v", err)
	}
}
