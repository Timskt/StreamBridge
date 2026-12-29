//go:build !lite && !liteweb

package recording

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func catalogRecorder(t *testing.T) (*Recorder, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "camera")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(".")
	_ = root.Close()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r := &Recorder{ctx: ctx, cancel: cancel, directory: info, done: make(chan struct{}), cfg: Config{Directory: dir, MaxBytes: 8 << 20}}
	t.Cleanup(cancel)
	return r, dir
}

func TestCompletedRecordingCatalogOrderAndBoundaries(t *testing.T) {
	r, dir := catalogRecorder(t)
	names := []string{
		"loop-20260606T120300.100000000Z-000005.ps",
		"event-20260606T120300.100000000Z-000006.ps",
		"event-20260606T120220.400000000Z-000004.ps",
		"loop-20260606T120200.500000000Z-1000000.ps",
	}
	for _, name := range append(append([]string(nil), names...), "loop-20260606T120500.100000000Z-000006.ps.partial", "manual.ps", "event-20260606T120300.100000000Z-+00006.ps") {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("completed fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "loop-20260606T120800.100000000Z-000006.ps"), 0700); err != nil {
		t.Fatal(err)
	}
	first, err := r.ListCompleted(t.Context(), "", 2)
	if err != nil || len(first.Files) != 2 || first.Files[0].Name != names[0] || first.NextBefore != names[1] || first.Files[1].Kind != "event" {
		t.Fatalf("invalid first page %+v, %v", first, err)
	}
	// Retention can remove the cursor and a newly completed recording can
	// arrive while the caller is on the next page.
	if err := os.Remove(filepath.Join(dir, names[1])); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "loop-20260606T120900.000000000Z-000007.ps"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := r.ListCompleted(t.Context(), first.NextBefore, 2)
	var got []string
	for _, file := range second.Files {
		got = append(got, file.Name)
	}
	if err != nil || !reflect.DeepEqual(got, names[2:]) || second.NextBefore != "" {
		t.Fatalf("unstable cursor %+v, %v", second, err)
	}
	file, info, err := r.OpenCompleted(names[0])
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	// An in-flight download retains its opened handle without preventing
	// the recorder from deleting the directory entry, including on Windows.
	if err := os.Remove(filepath.Join(dir, names[0])); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	if err != nil || !bytes.Equal(data, []byte("completed fixture")) || info.Size != int64(len(data)) {
		t.Fatalf("open handle lost recording after deletion: %v", err)
	}
	if _, _, err := r.OpenCompleted(names[0]); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("retired recording returned %v", err)
	}
	for _, invalid := range []string{"../" + names[2], "a\\" + names[2], names[2] + ".partial", names[2] + ":stream", "CON.ps", "loop-20260699T120000.000000000Z-000001.ps"} {
		if _, _, err := r.OpenCompleted(invalid); !errors.Is(err, ErrRecordingQuery) {
			t.Fatalf("invalid name %q returned %v", invalid, err)
		}
		if _, err := r.ListCompleted(t.Context(), invalid, 10); !errors.Is(err, ErrRecordingQuery) {
			t.Fatalf("invalid cursor %q returned %v", invalid, err)
		}
	}
	if _, err := r.ListCompleted(t.Context(), "", MaxCatalogPage+1); !errors.Is(err, ErrRecordingQuery) {
		t.Fatalf("oversize page returned %v", err)
	}
	r.cancel()
	if _, err := r.ListCompleted(t.Context(), "", 10); !errors.Is(err, ErrRecordingUnavailable) {
		t.Fatalf("closed recorder returned %v", err)
	}
}

func TestCompletedRecordingRejectsHardLinks(t *testing.T) {
	r, dir := catalogRecorder(t)
	name := "loop-20260606T120300.100000000Z-000005.ps"
	outside := filepath.Join(filepath.Dir(dir), "other-file")
	if err := os.WriteFile(outside, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(dir, name)); err != nil {
		t.Skip("hard links unavailable on the fixture filesystem:", err)
	}
	if _, _, err := r.OpenCompleted(name); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("hard link returned %v", err)
	}
	page, err := r.ListCompleted(t.Context(), "", 10)
	if err != nil || len(page.Files) != 0 {
		t.Fatalf("hard link listed: %+v, %v", page, err)
	}
}

func TestCompletedRecordingRejectsLinksAndChangedDirectory(t *testing.T) {
	r, dir := catalogRecorder(t)
	name := "loop-20260606T120300.100000000Z-000005.ps"
	outside := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(outside, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
		t.Skip("creating test symlinks requires local privileges:", err)
	}
	if _, _, err := r.OpenCompleted(name); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("symlink returned %v", err)
	}
	page, err := r.ListCompleted(t.Context(), "", 10)
	if err != nil || len(page.Files) != 0 {
		t.Fatalf("symlink listed: %+v, %v", page, err)
	}
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.OpenCompleted(name); !errors.Is(err, ErrRecordingUnavailable) {
		t.Fatalf("replacement directory returned %v", err)
	}
	if _, err := r.ListCompleted(t.Context(), "", 10); !errors.Is(err, ErrRecordingUnavailable) {
		t.Fatalf("replacement directory listed: %v", err)
	}
}
