//go:build !lite && !liteweb

package recording

import (
	"context"
	"errors"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const recordingTime = "20060102T150405.000000000Z"

func parseRecording(name string) (File, bool) {
	if len(name) > len("event--18446744073709551615.ps")+len(recordingTime) || !strings.HasSuffix(name, ".ps") {
		return File{}, false
	}
	kind, stampAndSeq, ok := strings.Cut(strings.TrimSuffix(name, ".ps"), "-")
	if !ok || (kind != "loop" && kind != "event") {
		return File{}, false
	}
	stamp, seq, ok := strings.Cut(stampAndSeq, "-")
	if !ok || len(stamp) != len(recordingTime) || len(seq) < 6 || seq[0] < '0' || seq[0] > '9' || (len(seq) > 6 && seq[0] == '0') {
		return File{}, false
	}
	monotonic, err := strconv.ParseUint(seq, 10, 64)
	if err != nil || monotonic == 0 {
		return File{}, false
	}
	when, err := time.Parse(recordingTime, stamp)
	if err != nil || when.Format(recordingTime) != stamp {
		return File{}, false
	}
	return File{Name: name, Kind: kind, StartedAt: when}, true
}

func newerRecording(a, b File) bool {
	if a.StartedAt.Equal(b.StartedAt) {
		return a.Name > b.Name
	}
	return a.StartedAt.After(b.StartedAt)
}

// catalogRoot binds the reader back to the same directory that was checked
// when the recorder started. Replacing or symlinking its configured path
// cannot move a stream into another recorder's directory.
func (r *Recorder) catalogRoot() (*os.Root, error) {
	if r == nil || r.ctx.Err() != nil || r.directory == nil {
		return nil, ErrRecordingUnavailable
	}
	select {
	case <-r.done:
		return nil, ErrRecordingUnavailable
	default:
	}
	root, err := os.OpenRoot(r.cfg.Directory)
	if err != nil {
		return nil, ErrRecordingUnavailable
	}
	current, err := root.Stat(".")
	if err != nil || !os.SameFile(r.directory, current) {
		_ = root.Close()
		return nil, ErrRecordingUnavailable
	}
	return root, nil
}

// ListCompleted scans the directory on demand in small chunks. The page and
// cursor are bounded independently of the number of retained recordings.
func (r *Recorder) ListCompleted(ctx context.Context, before string, limit int) (CatalogPage, error) {
	var cursor File
	if before != "" {
		var ok bool
		cursor, ok = parseRecording(before)
		if !ok {
			return CatalogPage{}, ErrRecordingQuery
		}
	}
	if limit < 1 || limit > MaxCatalogPage {
		return CatalogPage{}, ErrRecordingQuery
	}
	root, err := r.catalogRoot()
	if err != nil {
		return CatalogPage{}, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return CatalogPage{}, ErrRecordingUnavailable
	}
	defer dir.Close()
	files := make([]File, 0, limit+1)
	scanned := 0
	for {
		if err := ctx.Err(); err != nil {
			return CatalogPage{}, err
		}
		entries, readErr := dir.ReadDir(128)
		scanned += len(entries)
		// The recorder allows at most 100,000 files. Allow for the lock,
		// partials and a small number of ignored operator files.
		if scanned > 101024 {
			return CatalogPage{}, ErrRecordingScanBudget
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			file, ok := parseRecording(entry.Name())
			if !ok || (before != "" && !newerRecording(cursor, file)) {
				continue
			}
			pos := sort.Search(len(files), func(i int) bool { return newerRecording(file, files[i]) })
			if pos > limit {
				continue
			}
			info, err := root.Lstat(file.Name)
			if err != nil || !diskRecording(info, r.cfg.MaxBytes) || !privateRecordingEntry(root, file.Name, info) {
				continue
			}
			file.Size = info.Size()
			if len(files) < cap(files) {
				files = append(files, File{})
			}
			copy(files[pos+1:], files[pos:len(files)-1])
			files[pos] = file
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return CatalogPage{}, ErrRecordingUnavailable
		}
	}
	page := CatalogPage{Files: files}
	if len(files) > limit {
		page.Files = files[:limit]
		page.NextBefore = files[limit-1].Name
	}
	if r.ctx.Err() != nil {
		return CatalogPage{}, ErrRecordingUnavailable
	}
	return page, nil
}

func diskRecording(info os.FileInfo, limit int64) bool {
	return info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= limit && privateRecordingInfo(info)
}

// OpenCompleted returns an already-verified regular file. The caller owns
// the returned handle. On Windows os.Root shares delete access with retention.
func (r *Recorder) OpenCompleted(name string) (*os.File, File, error) {
	file, ok := parseRecording(name)
	if !ok {
		return nil, File{}, ErrRecordingQuery
	}
	root, err := r.catalogRoot()
	if err != nil {
		return nil, File{}, err
	}
	defer root.Close()
	before, err := root.Lstat(name)
	if err != nil || !diskRecording(before, r.cfg.MaxBytes) {
		return nil, File{}, ErrRecordingNotFound
	}
	handle, err := openRecordingFile(root, name)
	if err != nil {
		return nil, File{}, ErrRecordingNotFound
	}
	after, statErr := handle.Stat()
	current, pathErr := root.Lstat(name)
	if statErr != nil || pathErr != nil || r.ctx.Err() != nil || !diskRecording(after, r.cfg.MaxBytes) ||
		!diskRecording(current, r.cfg.MaxBytes) || !privateRecordingHandle(handle, after) || !os.SameFile(before, after) || !os.SameFile(after, current) {
		_ = handle.Close()
		return nil, File{}, ErrRecordingNotFound
	}
	file.Size = after.Size()
	return handle, file, nil
}
