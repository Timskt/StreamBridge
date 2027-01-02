//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const variableSnapshotLimit = 2 << 20

var errVariableSnapshotLocked = errors.New("variable snapshot is already owned by another gateway instance with this configuration")

type variableDisk struct {
	mu      sync.Mutex
	root    *os.Root
	lock    *os.File
	name    string
	pending string
}

// Running gateways own the snapshot. A standalone editor only configures the
// policy. Keep the lock inode in place across exits, including after cleanup.
func (s *Server) configureVariablePersistence(enabled bool) func() {
	paths := config.VariableSnapshotPaths(s.path)
	if !enabled {
		present := false
		for _, path := range paths {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				present = true
				break
			}
		}
		if !present {
			return func() {}
		}
	}
	disk, err := openVariableDisk(paths)
	if err != nil {
		// Keep video available when another instance owns the snapshot or the
		// config directory is read-only. Never use a fallback writable store.
		s.variablePersistenceUnavailable(err)
		return func() {}
	}
	// Validate the full snapshot before either installing or deleting it.
	// Decodable JSON can still have invalid values or history policies.
	store, err := newVariables(s.variableScopes...)
	if err == nil {
		var snapshot automation.VariableSnapshot
		snapshot, err = readVariableSnapshot(disk.root, disk.name)
		if err == nil {
			err = store.EnablePersistence(variablePrincipal, snapshot, disk.commit)
		}
	}
	if !enabled {
		if err == nil {
			err = disk.remove(disk.name)
		}
		disk.close()
		if err != nil {
			s.variablePersistenceUnavailable(err)
		}
		return func() {}
	}
	if err != nil {
		// Keep the core gateway running. Reject writes so a damaged snapshot
		// can be inspected without silently substituting an empty store.
		s.variablePersistenceUnavailable(err)
	} else {
		s.variablePersist = true
		s.variableWrites = new(variableWriteQueue)
		s.variableStore = store
	}
	return disk.close
}

func (s *Server) variablePersistenceUnavailable(err error) {
	s.variablePersistErr = errVariablePersistence
	if errors.Is(err, errVariableSnapshotLocked) {
		slog.Warn(errVariableSnapshotLocked.Error())
		return
	}
	slog.Warn("variable snapshot unavailable; check private files beside the gateway configuration")
}

func openVariableDisk(paths [3]string) (*variableDisk, error) {
	if CheckOutsideAssets(paths[0]) != nil {
		return nil, errVariablePersistence
	}
	root, err := os.OpenRoot(filepath.Dir(paths[0]))
	if err != nil {
		return nil, errVariablePersistence
	}
	lockName := filepath.Base(paths[1])
	lock, err := root.OpenFile(lockName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		if before, statErr := root.Lstat(lockName); statErr == nil && privateVariableEntry(before, 0) {
			lock, err = openWorkflowSetFile(root, lockName)
		}
	}
	disk := &variableDisk{root: root, lock: lock, name: filepath.Base(paths[0]), pending: filepath.Base(paths[2])}
	fail := func(err error) (*variableDisk, error) {
		disk.close()
		return nil, err
	}
	if err != nil {
		return fail(errVariablePersistence)
	}
	info, err := lock.Stat()
	if err != nil || !privateVariableEntry(info, 0) || !privateWorkflowSetFile(lock, info) {
		return fail(errVariablePersistence)
	}
	if err := lockBundleFile(lock); err != nil {
		return fail(errVariableSnapshotLocked)
	}
	entry, err := root.Lstat(lockName)
	if err != nil || !privateVariableEntry(entry, 0) || !os.SameFile(info, entry) {
		return fail(errVariablePersistence)
	}
	if err := disk.remove(disk.pending); err != nil {
		return fail(err)
	}
	return disk, nil
}

func (d *variableDisk) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.root != nil {
		_ = d.root.Close()
		d.root = nil
	}
	if d.lock != nil {
		_ = d.lock.Close()
		d.lock = nil
	}
}

func privateVariableEntry(info os.FileInfo, limit int64) bool {
	return info.Mode().IsRegular() && info.Size() <= limit && checkPrivateFile(info) == nil && privateWorkflowSetEntry(info)
}

func (d *variableDisk) remove(name string) error {
	entry, err := d.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !privateVariableEntry(entry, variableSnapshotLimit) {
		return errVariablePersistence
	}
	file, err := openWorkflowSetFile(d.root, name)
	if err != nil {
		return errVariablePersistence
	}
	opened, statErr := file.Stat()
	valid := statErr == nil && sameWorkflowSetFile(entry, opened) && privateWorkflowSetFile(file, opened)
	if file.Close() != nil || !valid || d.root.Remove(name) != nil {
		return errVariablePersistence
	}
	return nil
}

func readVariableSnapshot(root *os.Root, name string) (automation.VariableSnapshot, error) {
	var snapshot automation.VariableSnapshot
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot, nil
	}
	if err != nil || !privateVariableEntry(info, variableSnapshotLimit) {
		return snapshot, errVariablePersistence
	}
	file, err := openWorkflowSetFile(root, name)
	if err != nil {
		return snapshot, errVariablePersistence
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !privateVariableEntry(opened, variableSnapshotLimit) || !privateWorkflowSetFile(file, opened) || !os.SameFile(info, opened) {
		return snapshot, errVariablePersistence
	}
	data, err := io.ReadAll(io.LimitReader(file, variableSnapshotLimit+1))
	current, statErr := root.Lstat(name)
	if err != nil || statErr != nil || int64(len(data)) != info.Size() || !sameWorkflowSetFile(info, current) || decodeWorkflowPayload(data, &snapshot) != nil {
		return snapshot, errVariablePersistence
	}
	if snapshot.Revision == 0 && (len(snapshot.HistoryNamespaces) == 0 || len(snapshot.Values) != 0 || len(snapshot.History) != 0) {
		return snapshot, errVariablePersistence
	}
	return snapshot, nil
}

func (d *variableDisk) commit(snapshot automation.VariableSnapshot) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.root == nil {
		return errVariablePersistence
	}
	if snapshot.Revision == 0 && len(snapshot.HistoryNamespaces) == 0 {
		return d.remove(d.name)
	}
	// A private JSON snapshot is never embedded as HTML. Escaping a long
	// '<' or '&' string can otherwise push a valid value over its restore quota.
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(snapshot); err != nil || data.Len() > variableSnapshotLimit {
		return errVariablePersistence
	}
	if entry, err := d.root.Lstat(d.name); !errors.Is(err, os.ErrNotExist) && (err != nil || !privateVariableEntry(entry, variableSnapshotLimit)) {
		return errVariablePersistence
	}
	file, err := d.root.OpenFile(d.pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errVariablePersistence
	}
	defer d.root.Remove(d.pending)
	_, err = file.Write(data.Bytes())
	if err == nil {
		err = file.Sync()
	}
	if errors.Join(err, file.Close()) != nil || d.root.Rename(d.pending, d.name) != nil {
		return errVariablePersistence
	}
	return nil
}
