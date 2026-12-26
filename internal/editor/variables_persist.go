package editor

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"

	"streambridge/internal/automation"
)

const variableSnapshotSuffix = ".streambridge-variables.json"
const variableSnapshotLimit = 2 << 20

var errVariablePersistence = errors.New("variable persistence unavailable")

func variablePersistenceEnabled() bool { return os.Getenv("STREAMBRIDGE_PERSIST_VARIABLES") == "1" }

// syncVariableOverlays replaces residual on-disk values before serving the editor.
func (s *Server) syncVariableOverlays() {
	keys := s.gateway.VariableOverlayKeys(variableNamespace)
	if len(keys) == 0 {
		return
	}
	store, storeErr := s.variableStoreForEditor()
	if storeErr != nil {
		slog.Warn("variable snapshot unavailable")
	}
	for _, key := range keys {
		payload := json.RawMessage("null")
		found := false
		if storeErr == nil {
			value, ok, err := store.Get(variablePrincipal, variableNamespace, key)
			if err == nil && ok {
				payload, found = value.JSON, true
			}
		}
		updated, err := s.gateway.UpdateVariableOverlay(variableNamespace, key, payload)
		if err != nil {
			slog.Warn("variable overlay synchronization failed")
		}
		if found && (updated > 0 || err != nil) {
			// Keep watching after a partial write so expiration clears each binding.
			s.trackVariableOverlay(variableNamespace, key, string(payload), false)
		}
	}
}

func (s *Server) enableVariablePersistence(store *automation.Variables) error {
	path := s.path + variableSnapshotSuffix
	snapshot, err := readVariableSnapshot(path)
	if err != nil {
		return err
	}
	return store.EnablePersistence(variablePrincipal, variableNamespace, snapshot, func(snapshot automation.VariableSnapshot) error {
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
