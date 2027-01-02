//go:build !lite && !liteweb

package app

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

type appearanceCheckpointDisk struct {
	root         *os.Root
	lock         *os.File
	appearance   checkpointPaths
	programs     checkpointPaths
	appearanceOK bool
	programsOK   bool
}

type checkpointPaths struct {
	name    string
	pending string
	limit   int64
}

type checkpointFile[T any] struct {
	Version int          `json:"version"`
	Entries map[string]T `json:"entries"`
}

func openAppearanceCheckpointDisk(configPath string) (*appearanceCheckpointDisk, map[string]appearanceCheckpoint, map[string]virtualsource.Progress) {
	if configPath == "" {
		return nil, nil, nil
	}
	dir := filepath.Dir(configPath)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, nil, nil
	}
	if assets := os.Getenv("STREAMBRIDGE_ASSETS"); assets != "" {
		catalog, assetErr := filepath.EvalSymlinks(assets)
		resolved, err := filepath.EvalSymlinks(dir)
		rel, relErr := filepath.Rel(catalog, resolved)
		if err != nil || assetErr != nil && !errors.Is(assetErr, os.ErrNotExist) || assetErr == nil && relErr == nil && filepath.IsLocal(rel) {
			return nil, nil, nil
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, nil
	}
	paths := config.AppearanceCheckpointPaths(configPath)
	d := &appearanceCheckpointDisk{
		root:       root,
		appearance: checkpointPaths{filepath.Base(paths[0]), filepath.Base(paths[2]), appearanceCheckpointLimit},
		programs:   checkpointPaths{filepath.Base(paths[3]), filepath.Base(paths[4]), 64 << 10},
	}
	d.lock = lockedStateFile(root, filepath.Base(paths[1]), 0, true)
	if d.lock == nil {
		d.close()
		return nil, nil, nil
	}
	entries, ok := readCheckpoint(root, d.appearance, appearanceCheckpointCount, appearanceCheckpoint.valid)
	d.appearanceOK = ok && d.appearance.cleanPending(root)
	if !d.appearanceOK {
		entries = nil
	}
	now := time.Now()
	programs, ok := readCheckpoint(root, d.programs, config.MaxPersistedPrograms, func(point virtualsource.Progress) bool { return point.Valid(now) })
	d.programsOK = ok && d.programs.cleanPending(root)
	if !d.programsOK {
		programs = nil
	}
	return d, entries, programs
}

func (d *appearanceCheckpointDisk) close() {
	if d == nil {
		return
	}
	if d.lock != nil {
		_ = d.lock.Close()
	}
	_ = d.root.Close()
}

func (p checkpointPaths) cleanPending(root *os.Root) bool {
	if _, err := root.Lstat(p.pending); errors.Is(err, os.ErrNotExist) {
		return true
	}
	f := lockedStateFile(root, p.pending, p.limit, false)
	return f != nil && f.Close() == nil && root.Remove(p.pending) == nil
}

func readCheckpoint[T any](root *os.Root, p checkpointPaths, count int, valid func(T) bool) (map[string]T, bool) {
	if _, err := root.Lstat(p.name); errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	f := lockedStateFile(root, p.name, p.limit, false)
	if f == nil {
		return nil, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, p.limit+1))
	if err != nil || int64(len(raw)) > p.limit {
		return nil, false
	}
	var doc checkpointFile[T]
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&doc) != nil || dec.Decode(new(any)) != io.EOF || doc.Version != 1 || doc.Entries == nil || len(doc.Entries) > count {
		return nil, false
	}
	for key, point := range doc.Entries {
		if _, err := hex.DecodeString(key); len(key) != 64 || err != nil || !valid(point) {
			return nil, false
		}
	}
	return doc.Entries, true
}

func writeCheckpoint[T any](root *os.Root, p checkpointPaths, entries map[string]T) bool {
	raw, err := json.Marshal(checkpointFile[T]{Version: 1, Entries: entries})
	if err != nil || int64(len(raw)) > p.limit {
		return false
	}
	if _, err := root.Lstat(p.name); !errors.Is(err, os.ErrNotExist) {
		f := lockedStateFile(root, p.name, p.limit, false)
		if f == nil || f.Close() != nil {
			return false
		}
	}
	f, err := root.OpenFile(p.pending, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return false
	}
	defer root.Remove(p.pending)
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close()) == nil && root.Rename(p.pending, p.name) == nil
}
