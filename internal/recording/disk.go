//go:build !lite && !liteweb

package recording

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

type diskFile struct {
	path    string
	size    int64
	modTime time.Time
	final   bool
}
type openFile struct {
	kind        string
	file        *os.File
	temp, final string
	size        int64
}

var fileSequence atomic.Uint64

func pruneDirectory(dir string, cfg Config, now time.Time) (int64, int, error) {
	files, err := scanDirectory(dir)
	if err != nil {
		return 0, 0, err
	}
	var used int64
	var finished []diskFile
	for _, file := range files {
		if !file.final {
			if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return 0, 0, fmt.Errorf("remove incomplete recording: %w", err)
			}
			continue
		}
		used += file.size
		finished = append(finished, file)
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].modTime.Before(finished[j].modTime)
	})
	remove := func(file diskFile) error {
		if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove expired recording: %w", err)
		}
		used -= file.size
		return nil
	}
	remaining := finished[:0]
	for _, file := range finished {
		if cfg.RetainFor > 0 && now.Sub(file.modTime) > cfg.RetainFor {
			if err := remove(file); err != nil {
				return 0, 0, err
			}
			continue
		}
		remaining = append(remaining, file)
	}
	finished = remaining
	for len(finished) > cfg.MaxFiles {
		if err := remove(finished[0]); err != nil {
			return 0, 0, err
		}
		finished = finished[1:]
	}
	for used > cfg.MaxBytes && len(finished) > 0 {
		if err := remove(finished[0]); err != nil {
			return 0, 0, err
		}
		finished = finished[1:]
	}
	if used > cfg.MaxBytes {
		return 0, 0, errors.New("recording quota is occupied by unfinished files")
	}
	if len(finished) > cfg.MaxFiles {
		return 0, 0, errors.New("recording file count exceeds configured quota")
	}
	return used, len(finished), nil
}

func scanDirectory(dir string) ([]diskFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("scan recording directory: %w", err)
	}
	files := make([]diskFile, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !ownedName(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("inspect recording file: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, diskFile{
			path:    filepath.Join(dir, name),
			size:    info.Size(),
			modTime: info.ModTime(),
			final:   isFinalName(name),
		})
	}
	return files, nil
}

func ownedName(name string) bool {
	if !strings.HasPrefix(name, "loop-") && !strings.HasPrefix(name, "event-") {
		return false
	}
	return strings.HasSuffix(name, ".ps") || strings.HasSuffix(name, ".ps.partial")
}
func isFinalName(name string) bool {
	return strings.HasSuffix(name, ".ps")
}

func createOpenFile(dir, kind string) (*openFile, error) {
	if kind != "loop" && kind != "event" {
		return nil, errors.New("invalid recording file kind")
	}
	for attempt := 0; attempt < 8; attempt++ {
		sequence := fileSequence.Add(1)
		stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
		filename := fmt.Sprintf("%s-%s-%06d.ps", kind, stamp, sequence)
		final := filepath.Join(dir, filename)
		temp := final + ".partial"
		file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create recording file: %w", err)
		}
		return &openFile{
			kind:  kind,
			file:  file,
			temp:  temp,
			final: final,
		}, nil
	}
	return nil, errors.New("could not allocate a unique recording filename")
}

func (s *runState) open(kind string) (*openFile, error) {
	if err := s.makeRoom(0, 1); err != nil {
		return nil, err
	}
	file, err := createOpenFile(s.recorder.cfg.Directory, kind)
	if err != nil {
		return nil, err
	}
	s.active[file] = struct{}{}
	return file, nil
}

func (s *runState) write(file *openFile, data []byte) error {
	if file == nil || file.file == nil {
		return errors.New("recording file is closed")
	}
	if len(data) == 0 {
		return nil
	}
	if err := s.makeRoom(int64(len(data)), 0); err != nil {
		return err
	}
	written := 0
	for written < len(data) {
		n, err := file.file.Write(data[written:])
		if n > 0 {
			written += n
			file.size += int64(n)
			s.used += int64(n)
			s.recorder.addDiskBytes(int64(n))
		}
		if err != nil {
			return fmt.Errorf("write recording file: %w", err)
		}
		if n == 0 {
			return errors.New("write recording file returned no progress")
		}
	}
	return nil
}

func (s *runState) finish(file *openFile, commit bool) error {
	if file == nil {
		return nil
	}
	delete(s.active, file)
	var firstErr error
	if file.file != nil {
		if commit && file.size > 0 {
			if err := file.file.Sync(); err != nil {
				firstErr = fmt.Errorf("sync recording file: %w", err)
			}
		}
		if err := file.file.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("close recording file: %w", err)
		}
		file.file = nil
	}
	if commit && file.size > 0 && firstErr == nil {
		if err := os.Rename(file.temp, file.final); err != nil {
			firstErr = fmt.Errorf("finalize recording file: %w", err)
		} else {
			if directory, err := os.Open(s.recorder.cfg.Directory); err == nil {
				_ = directory.Sync()
				_ = directory.Close()
			}
			s.completed = append(s.completed, diskFile{
				path:    file.final,
				size:    file.size,
				modTime: time.Now(),
				final:   true,
			})
			s.recorder.countFinished(file.kind)
		}
	}
	if firstErr != nil || !commit || file.size == 0 {
		_ = os.Remove(file.temp)
		s.used -= file.size
		s.recorder.addDiskBytes(-file.size)
	}
	if firstErr == nil {
		s.enforceLimits()
	}
	return firstErr
}

func (s *runState) makeRoom(addBytes int64, addFiles int) error {
	if addBytes < 0 || addFiles < 0 {
		return errors.New("invalid recording quota request")
	}
	s.enforceRetention(time.Now())
	for (s.used+addBytes > s.recorder.cfg.MaxBytes ||
		len(s.completed)+s.staleFiles+len(s.active)+addFiles > s.recorder.cfg.MaxFiles) && len(s.completed) > 0 {
		if err := s.removeOldest(); err != nil {
			return err
		}
	}
	if s.used+addBytes > s.recorder.cfg.MaxBytes {
		return errors.New("recording byte quota exhausted")
	}
	if len(s.completed)+s.staleFiles+len(s.active)+addFiles > s.recorder.cfg.MaxFiles {
		return errors.New("recording file quota exhausted")
	}
	return nil
}

func (s *runState) enforceLimits() {
	_ = s.makeRoom(0, 0)
}

func (s *runState) enforceRetention(now time.Time) {
	retain := s.recorder.cfg.RetainFor
	if retain <= 0 {
		return
	}
	for i := 0; i < len(s.completed); {
		if now.Sub(s.completed[i].modTime) <= retain {
			i++
			continue
		}
		if err := s.removeAt(i); err != nil {
			s.recorder.report(err)
			i++
		}
	}
}

func (s *runState) removeOldest() error {
	if len(s.completed) == 0 {
		return nil
	}
	return s.removeAt(0)
}

func (s *runState) removeAt(index int) error {
	file := s.completed[index]
	if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove old recording: %w", err)
	}
	s.used -= file.size
	s.recorder.addDiskBytes(-file.size)
	s.completed = append(s.completed[:index], s.completed[index+1:]...)
	return nil
}
