//go:build !lite && !liteweb

package assets

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"streambridge/internal/overlaydata"
)

const Enabled = true

type Catalog struct {
	root *os.Root
}

type probeCacheEntry struct {
	info     os.FileInfo
	metadata Metadata
	expires  time.Time
	used     time.Time
}

var videoProbeCache = struct {
	sync.Mutex
	entries map[string]probeCacheEntry
}{}

var importSlots = make(chan struct{}, MaxConcurrentImports)
var contentSlots = make(chan struct{}, MaxConcurrentReads)

func FromEnvironment() (*Catalog, error) {
	directory := os.Getenv("STREAMBRIDGE_ASSETS")
	if directory == "" {
		return nil, ErrNotConfigured
	}
	return Open(directory)
}

func Open(directory string) (*Catalog, error) {
	if !filepath.IsAbs(directory) {
		return nil, ErrDirectory
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrDirectory
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, ErrDirectory
	}
	opened, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, ErrDirectory
	}
	openedInfo, err := opened.Stat()
	opened.Close()
	if err != nil || !os.SameFile(info, openedInfo) {
		root.Close()
		return nil, ErrDirectory
	}
	return &Catalog{root: root}, nil
}

func (c *Catalog) Close() error { return c.root.Close() }

// Usage measures the same files as the import quota, including files that are
// not exposed to the catalog. It discloses totals only.
func (c *Catalog) Usage(ctx context.Context) Usage {
	bytes, count, err := c.directoryUsage(ctx, "")
	return Usage{Bytes: bytes, Entries: count, Complete: err == nil}
}

// Remove deletes one validated catalog entry without following symlinks.
// The caller is responsible for checking application-level references first.
func (c *Catalog) Remove(name string) error {
	if IsOptimizedCopyName(strings.ToLower(name)) {
		return ErrVerifiedCleanup
	}
	return c.remove(name, FileRevision{})
}

func (c *Catalog) remove(name string, expected FileRevision) error {
	if !validName(name) {
		return ErrName
	}
	if _, _, ok := mediaKind(name); !ok {
		return ErrType
	}
	info, err := c.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil || !info.Mode().IsRegular() {
		return ErrNotRegular
	}
	if expected.info != nil && (expected.name != name || !sameRevision(expected.info, info)) {
		return ErrChanged
	}
	if err := c.root.Remove(name); err != nil {
		return ErrDirectory
	}
	key := c.cacheKey(name)
	videoProbeCache.Lock()
	delete(videoProbeCache.entries, key)
	videoProbeCache.Unlock()
	return nil
}

// ImportLimit returns the bounded request size for a supported local asset.
func ImportLimit(name string) (int64, error) {
	if !validName(name) {
		return 0, ErrName
	}
	kind, _, ok := mediaKind(name)
	if !ok {
		return 0, ErrType
	}
	switch kind {
	case "image":
		return MaxImageBytes, nil
	case "video":
		return MaxVideoBytes, nil
	case "text", "json":
		return MaxTextBytes, nil
	case "font":
		return MaxFontBytes, nil
	default:
		return 0, ErrType
	}
}

// Import streams one supported file into a private root-local temporary file,
// validates it, syncs it and atomically links it without replacing an entry.
func (c *Catalog) Import(ctx context.Context, name string, source io.Reader) (Metadata, error) {
	return c.importFile(ctx, name, source, FileRevision{})
}

// ImportDerivative additionally checks the source revision immediately before
// making the complete derivative visible in the catalog.
func (c *Catalog) ImportDerivative(ctx context.Context, name string, source io.Reader, revision FileRevision) (Metadata, error) {
	if revision.info == nil {
		return Metadata{}, ErrChanged
	}
	return c.importFile(ctx, name, source, revision)
}

func (c *Catalog) importFile(ctx context.Context, name string, source io.Reader, revision FileRevision) (Metadata, error) {
	limit, err := ImportLimit(name)
	if err != nil {
		return Metadata{}, err
	}
	if source == nil {
		return Metadata{}, ErrImportRead
	}
	select {
	case importSlots <- struct{}{}:
		defer func() { <-importSlots }()
	default:
		return Metadata{}, ErrImportBusy
	}
	ctx, cancel := context.WithTimeout(ctx, ImportTimeoutSeconds*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}
	if _, err := c.root.Lstat(name); err == nil {
		return Metadata{}, ErrExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return Metadata{}, ErrImportPublish
	}
	usedBytes, usedEntries, err := c.directoryUsage(ctx, "")
	if err != nil {
		return Metadata{}, err
	}
	if usedEntries >= MaxEntries || usedBytes >= MaxDirectoryBytes {
		return Metadata{}, ErrQuota
	}
	ext := strings.ToLower(filepath.Ext(name))
	temporary := ".upload-" + rand.Text() + ext
	file, err := c.root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return Metadata{}, ErrImportWrite
	}
	defer func() {
		file.Close()
		_ = c.root.Remove(temporary)
	}()

	buffer := make([]byte, 32<<10)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return Metadata{}, err
		}
		readSize := int64(len(buffer))
		if remaining := limit + 1 - size; readSize > remaining {
			readSize = remaining
		}
		n, readErr := source.Read(buffer[:readSize])
		if n > 0 {
			size += int64(n)
			if size > limit {
				return Metadata{}, ErrTooLarge
			}
			if _, err := file.Write(buffer[:n]); err != nil {
				return Metadata{}, ErrImportWrite
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return Metadata{}, ErrImportRead
		}
		if n == 0 {
			return Metadata{}, ErrImportRead
		}
	}
	kind, mediaType, _ := mediaKind(name)
	if size == 0 && kind != "text" {
		return Metadata{}, ErrInvalid
	}
	if err := file.Sync(); err != nil {
		return Metadata{}, ErrImportWrite
	}
	info, err := file.Stat()
	item := Metadata{File: name, Kind: kind, MediaType: mediaType, SizeBytes: size}
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return item, ErrChanged
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return item, ErrImportWrite
	}
	if err := c.validateOpened(ctx, &item, file, info); err != nil {
		return item, err
	}
	usedBytes, usedEntries, err = c.directoryUsage(ctx, temporary)
	if err != nil {
		return item, err
	}
	if usedEntries >= MaxEntries || usedBytes > MaxDirectoryBytes-size {
		return item, ErrQuota
	}
	if err := ctx.Err(); err != nil {
		return item, err
	}
	stagedInfo, err := c.root.Lstat(temporary)
	if err != nil || !stagedInfo.Mode().IsRegular() || !sameRevision(info, stagedInfo) {
		return item, ErrChanged
	}
	if revision.info != nil {
		if err := c.CheckRevision(revision); err != nil {
			return item, err
		}
	}
	if err := c.root.Link(temporary, name); err != nil {
		if _, statErr := c.root.Lstat(name); statErr == nil {
			return item, ErrExists
		}
		return item, ErrImportPublish
	}
	finalInfo, err := c.root.Lstat(name)
	if err != nil || !finalInfo.Mode().IsRegular() || !sameRevision(info, finalInfo) {
		_ = c.root.Remove(name)
		return item, ErrChanged
	}
	if err := c.root.Remove(temporary); err != nil {
		// The destination already names the fully synced and validated inode.
		// A stale hidden temporary link is harmless and will be pruned from
		// normal catalog listings. Never risk removing a concurrent replacement.
	}
	item.File = name
	if item.Kind == "video" {
		c.cacheVideo(name, finalInfo, item)
	}
	return item, nil
}

func (c *Catalog) directoryUsage(ctx context.Context, exclude string) (int64, int, error) {
	return c.scanUsage(ctx, exclude, nil)
}

func (c *Catalog) scanUsage(ctx context.Context, exclude string, visit func(string, int64)) (int64, int, error) {
	directory, err := c.root.Open(".")
	if err != nil {
		return 0, 0, ErrDirectory
	}
	defer directory.Close()
	var total int64
	var regular int
	for scanned := 0; scanned < MaxDirectoryEntries; {
		if err := ctx.Err(); err != nil {
			return total, regular, err
		}
		entries, readErr := directory.ReadDir(min(64, MaxDirectoryEntries-scanned))
		scanned += len(entries)
		for _, entry := range entries {
			if entry.Name() == exclude {
				continue
			}
			info, err := c.root.Lstat(entry.Name())
			if err != nil {
				return total, regular, ErrDirectory
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if entry.Name() == optimizationIndex {
				continue // The private registration index has a separate byte limit.
			}
			if info.Size() < 0 || total > math.MaxInt64-info.Size() {
				return total, regular, ErrQuota
			}
			total += info.Size()
			regular++
			if visit != nil {
				visit(entry.Name(), info.Size())
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return total, regular, ErrDirectory
		}
		if scanned == MaxDirectoryEntries {
			more, nextErr := directory.ReadDir(1)
			if nextErr != nil && nextErr != io.EOF {
				return total, regular, ErrDirectory
			}
			if len(more) != 0 {
				return total, regular, ErrQuota
			}
		}
	}
	return total, regular, nil
}

// List never launches ffprobe. Images are checked with DecodeConfig, while
// video entries require an explicit Probe before their metadata is accepted.
func (c *Catalog) List(ctx context.Context) (Inventory, error) {
	result := Inventory{Items: []Metadata{}}
	directory, err := c.root.Open(".")
	if err != nil {
		return result, ErrDirectory
	}
	defer directory.Close()
	var names []string
	for scanned := 0; scanned < MaxDirectoryEntries; {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		entries, readErr := directory.ReadDir(min(64, MaxDirectoryEntries-scanned))
		scanned += len(entries)
		for _, entry := range entries {
			if entry.Type().IsRegular() && validName(entry.Name()) {
				if _, _, ok := mediaKind(entry.Name()); ok {
					names = append(names, entry.Name())
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return result, ErrDirectory
		}
		if scanned == MaxDirectoryEntries {
			more, nextErr := directory.ReadDir(1)
			if nextErr != nil && nextErr != io.EOF {
				return result, ErrDirectory
			}
			result.Truncated = len(more) != 0
		}
	}
	slices.Sort(names)
	if len(names) > MaxEntries {
		result.Truncated = true
		names = names[:MaxEntries]
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		item, file, before, err := c.open(name)
		if file != nil {
			if err == nil {
				if item.Kind == "video" {
					if cached, ok := c.cachedVideo(name, before); ok {
						item = cached
					} else {
						item.Issue = "probe_required"
					}
				} else {
					err = inspectNonVideo(&item, file)
				}
			}
			after, statErr := file.Stat()
			if err == nil && (statErr != nil || !sameRevision(before, after)) {
				item.Validated, item.Issue = false, "changed_during_probe"
			}
			file.Close()
		}
		if err != nil && item.File == "" {
			continue // Removed files and symlinks never become catalog entries.
		}
		result.Items = append(result.Items, item)
	}
	return result, nil
}

func (c *Catalog) Probe(ctx context.Context, name string) (Metadata, error) {
	return c.probe(ctx, name, false)
}

// ProbeForPlayback waits for the bounded probe slot. The five-second budget
// includes that wait, and a stopped rendition cancels it immediately.
func (c *Catalog) ProbeForPlayback(ctx context.Context, name string) (Metadata, error) {
	return c.probe(ctx, name, true)
}

func (c *Catalog) probe(ctx context.Context, name string, wait bool) (Metadata, error) {
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}
	item, file, before, err := c.open(name)
	if file != nil {
		defer file.Close()
	}
	if err != nil {
		return item, err
	}
	if err := validateOpened(ctx, &item, file, before, wait); err != nil {
		return item, err
	}
	if item.Kind == "video" {
		after, _ := file.Stat()
		c.cacheVideo(name, after, item)
	}
	return item, nil
}

func (c *Catalog) validateOpened(ctx context.Context, item *Metadata, file *os.File, before os.FileInfo) error {
	return validateOpened(ctx, item, file, before, false)
}

func validateOpened(ctx context.Context, item *Metadata, file *os.File, before os.FileInfo, wait bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var err error
	if item.Kind == "video" {
		err = inspectVideo(ctx, item, file, wait)
	} else {
		err = inspectNonVideo(item, file)
	}
	if err != nil {
		return err
	}
	after, err := file.Stat()
	if err != nil || !sameRevision(before, after) {
		item.Validated, item.Issue = false, "changed_during_probe"
		return ErrChanged
	}
	return nil
}

// ReadImage returns a validated snapshot for authenticated image previews.
// Fonts, text and video remain metadata-only catalog entries.
func (c *Catalog) ReadImage(ctx context.Context, name string) ([]byte, Metadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, Metadata{}, err
	}
	select {
	case contentSlots <- struct{}{}:
		defer func() { <-contentSlots }()
	default:
		return nil, Metadata{}, ErrReadBusy
	}
	item, file, before, err := c.open(name)
	if file != nil {
		defer file.Close()
	}
	if err != nil {
		return nil, item, err
	}
	if item.Kind != "image" {
		return nil, Metadata{}, ErrType
	}
	data := make([]byte, int(before.Size()))
	if _, err := io.ReadFull(file, data); err != nil {
		return nil, item, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return nil, Metadata{}, err
	}
	after, err := file.Stat()
	if err != nil || !sameRevision(before, after) {
		return nil, item, ErrChanged
	}
	if err := inspectImage(&item, bytes.NewReader(data)); err != nil {
		return nil, item, err
	}
	return data, item, nil
}

// OpenVideo returns a validated, seekable file handle for a bounded HTTP
// preview. The caller must close the handle to release a reader slot.
func (c *Catalog) OpenVideo(ctx context.Context, name string) (*VideoHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case contentSlots <- struct{}{}:
	default:
		return nil, ErrReadBusy
	}
	keepSlot := false
	defer func() {
		if !keepSlot {
			<-contentSlots
		}
	}()
	item, file, before, err := c.open(name)
	if err != nil {
		return nil, err
	}
	if item.Kind != "video" {
		file.Close()
		return nil, ErrType
	}
	if cached, ok := c.cachedVideo(name, before); ok {
		item = cached
	} else {
		if err := c.validateOpened(ctx, &item, file, before); err != nil {
			file.Close()
			return nil, err
		}
		after, statErr := file.Stat()
		if statErr != nil {
			file.Close()
			return nil, ErrChanged
		}
		c.cacheVideo(name, after, item)
	}
	// A cold metadata probe reads the private stage from this file handle and
	// leaves its offset at EOF. Return every opened video at offset zero so the
	// authenticated range reader and other callers see the same bytes on cold
	// and cached probes.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return nil, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		file.Close()
		return nil, err
	}
	keepSlot = true
	return &VideoHandle{File: file, Metadata: item}, nil
}

type VideoHandle struct {
	File     *os.File
	Metadata Metadata
	once     sync.Once
}

func (h *VideoHandle) Close() error {
	var err error
	h.once.Do(func() {
		err = h.File.Close()
		<-contentSlots
	})
	return err
}

func (c *Catalog) cacheKey(name string) string { return c.root.Name() + "\x00" + name }

func (c *Catalog) cachedVideo(name string, info os.FileInfo) (Metadata, bool) {
	key := c.cacheKey(name)
	now := time.Now()
	videoProbeCache.Lock()
	defer videoProbeCache.Unlock()
	entry, ok := videoProbeCache.entries[key]
	if !ok {
		return Metadata{}, false
	}
	if !now.Before(entry.expires) || !sameRevision(entry.info, info) {
		delete(videoProbeCache.entries, key)
		return Metadata{}, false
	}
	entry.used = now
	videoProbeCache.entries[key] = entry
	return entry.metadata, true
}

func (c *Catalog) cacheVideo(name string, info os.FileInfo, item Metadata) {
	key := c.cacheKey(name)
	now := time.Now()
	item.File = name
	videoProbeCache.Lock()
	defer videoProbeCache.Unlock()
	if videoProbeCache.entries == nil {
		videoProbeCache.entries = make(map[string]probeCacheEntry)
	}
	for cachedKey, entry := range videoProbeCache.entries {
		if !now.Before(entry.expires) {
			delete(videoProbeCache.entries, cachedKey)
		}
	}
	if _, ok := videoProbeCache.entries[key]; !ok && len(videoProbeCache.entries) >= MaxProbeCacheEntries {
		var oldestKey string
		var oldest time.Time
		for cachedKey, entry := range videoProbeCache.entries {
			if oldestKey == "" || entry.used.Before(oldest) {
				oldestKey, oldest = cachedKey, entry.used
			}
		}
		delete(videoProbeCache.entries, oldestKey)
	}
	videoProbeCache.entries[key] = probeCacheEntry{
		info: info, metadata: item, expires: now.Add(ProbeCacheSeconds * time.Second), used: now,
	}
}

func (c *Catalog) open(name string) (Metadata, *os.File, os.FileInfo, error) {
	if !validName(name) {
		return Metadata{}, nil, nil, ErrName
	}
	kind, mediaType, ok := mediaKind(name)
	if !ok {
		return Metadata{}, nil, nil, ErrType
	}
	info, err := c.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return Metadata{}, nil, nil, ErrNotFound
	}
	if err != nil || !info.Mode().IsRegular() {
		return Metadata{}, nil, nil, ErrNotRegular
	}
	item := Metadata{File: name, Kind: kind, MediaType: mediaType, SizeBytes: info.Size()}
	limit := int64(MaxImageBytes)
	switch kind {
	case "video":
		limit = MaxVideoBytes
		item.ProbeRequired = true
	case "text", "json":
		limit = MaxTextBytes
	case "font":
		limit = MaxFontBytes
	}
	if info.Size() < 0 || info.Size() > limit || (info.Size() == 0 && kind != "text") {
		item.Issue, item.ProbeRequired = "file_size", false
		return item, nil, nil, ErrInvalid
	}
	file, err := c.root.Open(name)
	if err != nil {
		return Metadata{}, nil, nil, ErrNotRegular
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !sameRevision(info, opened) {
		file.Close()
		return Metadata{}, nil, nil, ErrChanged
	}
	return item, file, opened, nil
}

func sameRevision(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func inspectImage(item *Metadata, file io.Reader) error {
	dimensions, format, err := image.DecodeConfig(io.LimitReader(file, MaxImageHeaderBytes))
	expected := "jpeg"
	if item.MediaType == "image/png" {
		expected = "png"
	}
	if err != nil || format != expected {
		item.Issue = "image_format"
		return ErrInvalid
	}
	item.Width, item.Height = dimensions.Width, dimensions.Height
	if dimensions.Width < 1 || dimensions.Height < 1 || dimensions.Width > MaxDimension || dimensions.Height > MaxDimension {
		item.Issue = "image_dimensions"
		return ErrInvalid
	}
	item.Validated = true
	return nil
}

func inspectNonVideo(item *Metadata, file *os.File) error {
	switch item.Kind {
	case "image":
		return inspectImage(item, file)
	case "text", "json":
		data, err := io.ReadAll(io.LimitReader(file, MaxTextBytes+1))
		if err != nil || len(data) > MaxTextBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			item.Issue = "text_content"
			return ErrInvalid
		}
		if item.Kind == "json" {
			if _, err := overlaydata.Parse(data); err != nil {
				item.Issue = "json_object"
				return ErrInvalid
			}
		}
	case "font":
		if item.SizeBytes == 0 || item.SizeBytes > MaxFontBytes {
			item.Issue = "font_size"
			return ErrInvalid
		}
	default:
		return ErrType
	}
	item.Validated = true
	return nil
}

func validName(name string) bool {
	if len(name) == 0 || len(name) > MaxFilenameBytes || name[0] == '.' || !filepath.IsLocal(name) {
		return false
	}
	for _, c := range []byte(name) {
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func mediaKind(name string) (string, string, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image", "image/png", true
	case ".jpg", ".jpeg":
		return "image", "image/jpeg", true
	case ".mp4":
		return "video", "video/mp4", true
	case ".mkv":
		return "video", "video/x-matroska", true
	case ".ts":
		return "video", "video/mp2t", true
	case ".txt":
		return "text", "text/plain", true
	case ".json":
		return "json", "application/json", true
	case ".ttf":
		return "font", "font/ttf", true
	case ".ttc":
		return "font", "font/collection", true
	case ".otf":
		return "font", "font/otf", true
	default:
		return "", "", false
	}
}
