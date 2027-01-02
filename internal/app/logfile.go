package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"streambridge/internal/config"
)

const logMarker = "# streambridge-events-v1 "
const headerSize = int64(len(logMarker)) + 20 + 1

func slotName(path string, index int) string {
	if index == 0 {
		return path
	}
	return path + "." + strconv.Itoa(index)
}

// CheckLogPaths runs before the editor creates its temporary code file. Compare
// parent identities as well, since a prospective file need not exist yet.
func (o Options) CheckLogPaths() error {
	if o.LogFile == "" {
		return nil
	}
	if o.LogMaxMiB < 1 || o.LogMaxMiB > 1024 || o.LogFiles < 1 || o.LogFiles > 16 {
		return errors.New("--log-max-mib must be 1-1024 and --log-files must be 1-16")
	}
	base := filepath.Base(o.LogFile)
	if !filepath.IsAbs(o.LogFile) || filepath.Clean(o.LogFile) != o.LogFile || !filepath.IsLocal(base) || strings.TrimRight(base, " .") != base {
		return errors.New("--log-file must be a clean absolute file path")
	}
	dir, err := os.Stat(filepath.Dir(o.LogFile))
	if err != nil || !dir.IsDir() {
		return errors.New("--log-file needs an existing directory")
	}
	exe, err := os.Executable()
	if err != nil {
		return errors.New("cannot determine gateway executable for log path checks")
	}
	paths := []string{o.ConfigFile, o.WatchPath, o.WebCodeFile, o.WebReadOnlyCodeFile, o.WebAccountsFile, o.DiagnosticsFile, exe, exe + ".previous"}
	if o.ConfigFile != "" {
		snapshots := config.VariableSnapshotPaths(o.ConfigFile)
		paths = append(paths, snapshots[:]...)
		checkpoints := config.AppearanceCheckpointPaths(o.ConfigFile)
		paths = append(paths, checkpoints[:]...)
	}
	for _, reserved := range paths {
		if reserved == "" {
			continue
		}
		parent, err := os.Stat(filepath.Dir(reserved))
		if err != nil {
			return errors.New("cannot verify a reserved gateway directory for --log-file")
		}
		info, err := os.Stat(reserved)
		if err != nil && !os.IsNotExist(err) {
			return errors.New("cannot verify a reserved gateway file for --log-file")
		}
		for i := range o.LogFiles {
			path := slotName(o.LogFile, i)
			logInfo, _ := os.Lstat(path)
			if os.SameFile(dir, parent) && strings.EqualFold(filepath.Base(path), filepath.Base(reserved)) || os.SameFile(info, logInfo) {
				return errors.New("choose separate paths for logs, configuration, diagnostics, editor code and executable")
			}
		}
	}
	return nil
}

// Keep locked file descriptors for every existing slot. Rotation only changes
// their contents, never replacing or unlinking a path supplied by an operator.
type logRing struct {
	mu         sync.Mutex
	files      []*os.File
	index      int
	generation uint64
	limit      int64
	size       int64
	failure    error
	warnings   io.Writer
}

func openLogRing(path string, count int, limit int64, warnings io.Writer) (*logRing, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, errors.New("cannot open log directory")
	}
	defer root.Close()
	ring := &logRing{files: make([]*os.File, count), limit: limit, warnings: warnings}
	for i := range ring.files {
		name := slotName(filepath.Base(path), i)
		file, generation, size, err := openSlot(root, name, limit)
		if err != nil {
			return nil, errors.Join(err, ring.Close())
		}
		ring.files[i] = file
		if i == 0 || generation > ring.generation {
			ring.index, ring.generation, ring.size = i, generation, size
		}
	}
	return ring, nil
}

func openSlot(root *os.Root, name string, limit int64) (*os.File, uint64, int64, error) {
	before, err := root.Lstat(name)
	flags := os.O_RDWR
	if os.IsNotExist(err) {
		flags |= os.O_CREATE | os.O_EXCL
	} else if err != nil || !before.Mode().IsRegular() || before.Size() > limit || before.Size() < headerSize {
		return nil, 0, 0, errors.New("log path must be unused or an existing StreamBridge event log within the size limit")
	}
	file, err := root.OpenFile(name, flags, 0600)
	if err != nil {
		return nil, 0, 0, errors.New("cannot open event log")
	}
	reject := func() (*os.File, uint64, int64, error) {
		return nil, 0, 0, errors.Join(errors.New("event log is in use, not private or belongs to another file"), file.Close())
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || before != nil && !os.SameFile(before, info) || !privateAndLocked(file, info) {
		return reject()
	}
	var generation uint64
	if before == nil {
		if _, err := fmt.Fprintf(file, "%s%020d\n", logMarker, generation); err != nil {
			return reject()
		}
		return file, generation, headerSize, nil
	}
	var data [headerSize]byte
	if _, err := io.ReadFull(file, data[:]); err != nil || string(data[:len(logMarker)]) != logMarker || data[headerSize-1] != '\n' {
		return reject()
	}
	generation, err = strconv.ParseUint(string(data[len(logMarker):headerSize-1]), 10, 64)
	if err != nil || generation == ^uint64(0) {
		return reject()
	}
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil || size > limit {
		return reject()
	}
	return file, generation, size, nil
}

func (r *logRing) rotate() error {
	r.index = (r.index + 1) % len(r.files)
	r.generation++
	f := r.files[r.index]
	// Keep the ownership marker even if the process is interrupted mid-rotation.
	if err := f.Truncate(headerSize); err != nil {
		return err
	}
	if _, err := f.Seek(int64(len(logMarker)), io.SeekStart); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "%020d\n", r.generation); err != nil {
		return err
	}
	r.size = headerSize
	return nil
}

func (r *logRing) Write(data []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return 0, r.failure
	}
	if len(r.files) == 0 {
		return 0, os.ErrClosed
	}
	if int64(len(data)) > r.limit-headerSize {
		return 0, io.ErrShortWrite
	}
	if r.size+int64(len(data)) > r.limit {
		r.failure = r.rotate()
	}
	var n int
	if r.failure == nil {
		n, r.failure = r.files[r.index].Write(data)
		r.size += int64(n)
	}
	if r.failure != nil {
		// slog discards handler errors. Report once without re-entering slog.
		fmt.Fprintln(r.warnings, "StreamBridge event log write failed, check disk space and permissions. Continuing on stderr.")
	}
	return n, r.failure
}

func (r *logRing) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var err error
	for _, f := range r.files {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}
	r.files = nil
	return err
}

func (o Options) openLogger(level *slog.LevelVar, stderr io.Writer) (*slog.Logger, func(), error) {
	console := slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level, ReplaceAttr: redactLogAttr})
	if o.LogFile == "" {
		return slog.New(console), func() {}, nil
	}
	if err := o.CheckLogPaths(); err != nil {
		return nil, nil, err
	}
	ring, err := openLogRing(o.LogFile, o.LogFiles, int64(o.LogMaxMiB)*bytesPerMiB, stderr)
	if err != nil {
		return nil, nil, err
	}
	file := eventHandler{slog.NewTextHandler(ring, &slog.HandlerOptions{Level: level})}
	logger := slog.New(slog.NewMultiHandler(console, file))
	return logger, func() {
		if slog.Default() == logger {
			slog.SetDefault(slog.New(console))
		}
		if ring.Close() != nil {
			fmt.Fprintln(stderr, "StreamBridge event log close failed")
		}
	}, nil
}
