//go:build !lite && !liteweb

package app

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"streambridge/internal/enhance"
)

const (
	baselineName    = "streambridge-baselines.json"
	baselineLimit   = 256 << 10
	baselineMaxKeys = 64
	baselineJobs    = 128
)

// Each gateway owns its own queue, worker and directory lease. No disk I/O
// under the gateway/processing/measurement locks. Only an applied variant
// receives a store, so rendering a draft cannot modify live measurements.
type enhancementBaselineStore struct {
	dir    string
	mu     sync.Mutex
	jobs   []func(*baselineDisk)
	done   chan struct{}
	closed bool
	disk   *baselineDisk
}

func (s *enhancementBaselineStore) init() {
	s.dir = os.Getenv("STREAMBRIDGE_ENHANCEMENT_STATE")
}

func (v *variant) setEnhancementStorage(store *enhancementBaselineStore, sourceID string) {
	if store.dir != "" && v.spec.Enhancement != nil {
		v.processing.SetEnhancementStorage(store, sourceID)
	}
}

func (s *enhancementBaselineStore) submit(job func(*baselineDisk)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" || s.closed || len(s.jobs) >= baselineJobs {
		return false
	}
	s.jobs = append(s.jobs, job)
	if s.done == nil {
		s.done = make(chan struct{})
		go s.drain()
	}
	return true
}

func (s *enhancementBaselineStore) drain() {
	if s.disk == nil {
		s.disk = openBaselineDisk(s.dir)
	}
	for {
		s.mu.Lock()
		if len(s.jobs) == 0 {
			s.jobs = nil
			if s.closed {
				disk := s.disk
				s.disk = nil
				s.mu.Unlock()
				disk.close()
				s.mu.Lock()
			}
			close(s.done)
			s.done = nil
			s.mu.Unlock()
			return
		}
		job := s.jobs[0]
		s.jobs[0] = nil
		s.jobs = s.jobs[1:]
		s.mu.Unlock()
		job(s.disk)
	}
}

func (s *enhancementBaselineStore) close() {
	s.mu.Lock()
	s.closed = true
	done := s.done
	if done == nil {
		disk := s.disk
		s.disk = nil
		s.mu.Unlock()
		disk.close()
		return
	}
	s.mu.Unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		slog.Warn("enhancement baseline checkpoint is still pending at shutdown")
	}
}

func (s *enhancementBaselineStore) Load(key string, done func(enhance.Baseline, bool)) bool {
	return s.submit(func(d *baselineDisk) {
		if d == nil {
			done(enhance.Baseline{}, false)
			return
		}
		done(d.data.Entries[key], true)
	})
}

func (s *enhancementBaselineStore) Save(key string, snapshot func() enhance.Baseline, done func(bool)) bool {
	return s.submit(func(d *baselineDisk) {
		done(d != nil && d.save(key, snapshot()))
	})
}

type baselineDisk struct {
	root *os.Root
	lock *os.File
	data baselineFile
}

type baselineFile struct {
	Version int                         `json:"version"`
	Entries map[string]enhance.Baseline `json:"entries"`
}

func (d *baselineDisk) close() {
	if d != nil {
		if d.lock != nil {
			d.lock.Close()
		}
		d.root.Close()
	}
}

func openBaselineDisk(path string) *baselineDisk {
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil
	}
	if assets := os.Getenv("STREAMBRIDGE_ASSETS"); assets != "" {
		catalog, err := filepath.EvalSymlinks(assets)
		directory, resolveErr := filepath.EvalSymlinks(path)
		rel, relErr := filepath.Rel(catalog, directory)
		if err != nil || resolveErr != nil || relErr == nil && filepath.IsLocal(rel) {
			return nil
		}
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil
	}
	d := &baselineDisk{root: root, data: baselineFile{Version: 1, Entries: make(map[string]enhance.Baseline)}}
	d.lock = d.privateFile(baselineName+".lock", true)
	if d.lock == nil || !d.read() || !d.cleanPending() {
		d.close()
		return nil
	}
	return d
}

func (d *baselineDisk) privateFile(name string, create bool) *os.File {
	return lockedStateFile(d.root, name, baselineLimit, create)
}

func lockedStateFile(root *os.Root, name string, limit int64, create bool) *os.File {
	flags := os.O_RDONLY
	before, err := root.Lstat(name)
	if create && errors.Is(err, os.ErrNotExist) {
		flags = os.O_CREATE | os.O_EXCL | os.O_RDWR
	} else if err != nil || !before.Mode().IsRegular() || before.Size() > limit || create && before.Size() != 0 {
		return nil
	} else if create {
		flags = os.O_RDWR
	}
	file, err := openBaselineFile(root, name, flags)
	if err != nil {
		return nil
	}
	info, err := file.Stat()
	entry, statErr := root.Lstat(name)
	if err != nil || statErr != nil || !entry.Mode().IsRegular() || !info.Mode().IsRegular() || info.Size() > limit || !os.SameFile(info, entry) || before != nil && !os.SameFile(info, before) || !privateAndLocked(file, info) {
		file.Close()
		return nil
	}
	return file
}

func (d *baselineDisk) cleanPending() bool {
	const name = baselineName + ".tmp"
	if _, err := d.root.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return true
	}
	f := d.privateFile(name, false)
	return f != nil && f.Close() == nil && d.root.Remove(name) == nil
}

func (d *baselineDisk) read() bool {
	if _, err := d.root.Lstat(baselineName); errors.Is(err, os.ErrNotExist) {
		return true
	}
	f := d.privateFile(baselineName, false)
	if f == nil {
		return false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, baselineLimit+1))
	if err != nil || len(raw) > baselineLimit {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	// Decode slices first: encoding/json silently pads or truncates fixed
	// arrays. A malformed snapshot cannot be used as a camera reference.
	var data struct {
		Version int                         `json:"version"`
		Entries map[string][]enhance.Bucket `json:"entries"`
	}
	if decoder.Decode(&data) != nil || decoder.Decode(new(any)) != io.EOF || data.Version != 1 || data.Entries == nil || len(data.Entries) > baselineMaxKeys {
		return false
	}
	now := time.Now()
	for key, history := range data.Entries {
		if _, err := hex.DecodeString(key); len(key) != 64 || err != nil || strings.ToLower(key) != key || len(history) != len(enhance.Baseline{}) {
			return false
		}
		for i, b := range history {
			if b == (enhance.Bucket{}) {
				continue
			}
			if b.Mean < 0 || b.Mean > 255 || b.Sharpness < 0 || b.Sharpness > 100 || b.Samples == 0 || b.Samples > 10000 || b.Last <= 0 {
				return false
			}
			if !b.Current(now) || time.Unix(b.Last, 0).Hour() != i {
				history[i] = enhance.Bucket{}
			}
		}
		d.data.Entries[key] = enhance.Baseline(history)
	}
	return true
}

func (d *baselineDisk) save(key string, snapshot enhance.Baseline) bool {
	// Keep only current hourly aggregates. Drop the least recently updated
	// rendition before accepting a new one at capacity.
	now := time.Now()
	entries := maps.Clone(d.data.Entries)
	entries[key] = snapshot
	oldest, oldestKey := now.Unix()+1, ""
	for k, history := range entries {
		var latest int64
		for i, b := range history {
			if !b.Current(now) {
				history[i] = enhance.Bucket{}
			} else {
				latest = max(latest, b.Last)
			}
		}
		if latest == 0 {
			delete(entries, k)
			continue
		}
		entries[k] = history
		if k != key && latest < oldest {
			oldest, oldestKey = latest, k
		}
	}
	if len(entries) > baselineMaxKeys {
		delete(entries, oldestKey)
	}
	if _, err := d.root.Lstat(baselineName); !errors.Is(err, os.ErrNotExist) {
		f := d.privateFile(baselineName, false)
		if f == nil || f.Close() != nil {
			return false
		}
	}
	data := baselineFile{Version: d.data.Version, Entries: entries}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > baselineLimit {
		return false
	}
	const pending = baselineName + ".tmp"
	f, err := d.root.OpenFile(pending, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return false
	}
	defer d.root.Remove(pending)
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if errors.Join(err, f.Close()) != nil || d.root.Rename(pending, baselineName) != nil {
		return false
	}
	d.data = data
	return true
}
