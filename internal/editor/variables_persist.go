package editor

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const variableSnapshotSuffix = ".streambridge-variables.json"
const variableSnapshotLimit = 2 << 20

var errVariablePersistence = errors.New("variable persistence unavailable")

func variablePersistenceEnabled() bool { return os.Getenv("STREAMBRIDGE_PERSIST_VARIABLES") == "1" }

// syncVariableOverlays refreshes every active binding at startup and after a
// successful editor reload. Serialize the read/write pair with live updates.
func (s *Server) syncVariableOverlays() {
	s.variableMutationMu.Lock()
	defer s.variableMutationMu.Unlock()
	s.variableMu.Lock()
	clear(s.variableWatch)
	s.wakeVariableWatcherLocked()
	s.variableMu.Unlock()
	var store *automation.Variables
	var storeErr error
	for _, namespace := range config.VariableNamespaces() {
		keys := s.gateway.VariableOverlayKeys(namespace)
		if len(keys) == 0 {
			continue
		}
		if store == nil && storeErr == nil {
			store, storeErr = s.variableStoreForEditor()
			if storeErr != nil {
				slog.Warn("variable snapshot unavailable")
			}
		}
		for _, key := range keys {
			var live *automation.Variable
			if storeErr == nil {
				value, ok, err := store.Get(variablePrincipal, namespace, key)
				if err == nil && ok {
					live = &value
				}
			}
			if result := s.updateVariableOverlay(namespace, key, live); result["error"] != nil {
				slog.Warn("variable overlay synchronization failed")
			}
		}
	}
}

func (s *Server) enableVariablePersistence(store *automation.Variables) error {
	path := s.path + variableSnapshotSuffix
	snapshot, err := readVariableSnapshot(path)
	if err != nil {
		return err
	}
	return store.EnablePersistence(variablePrincipal, snapshot, func(snapshot automation.VariableSnapshot) error {
		data, err := json.Marshal(snapshot)
		if err != nil || len(data) > variableSnapshotLimit {
			return errVariablePersistence
		}
		if err := atomicPrivateWrite(path, data); err != nil {
			return errVariablePersistence
		}
		return nil
	})
}

func readVariableSnapshot(path string) (automation.VariableSnapshot, error) {
	var snapshot automation.VariableSnapshot
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > variableSnapshotLimit || checkPrivateFile(info) != nil {
		return snapshot, errVariablePersistence
	}
	file, err := os.Open(path)
	if err != nil {
		return snapshot, errVariablePersistence
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return snapshot, errVariablePersistence
	}
	data, err := io.ReadAll(io.LimitReader(file, variableSnapshotLimit+1))
	if err != nil || len(data) > variableSnapshotLimit || decodeWorkflowPayload(data, &snapshot) != nil {
		return snapshot, errVariablePersistence
	}
	return snapshot, nil
}
