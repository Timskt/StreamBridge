//go:build !lite && !liteweb

package assets

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PortableMediaName is deliberately narrower than catalog imports. Scene
// archives exchange pictures and video, not text, fonts or runtime data.
func PortableMediaName(name string) (int64, error) {
	limit, err := ImportLimit(name)
	if err != nil {
		return 0, err
	}
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "COM0", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT0", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return 0, ErrName
	}
	kind, _, _ := mediaKind(name)
	if kind != "image" && kind != "video" {
		return 0, ErrType
	}
	return limit, nil
}

type PortableMedia struct {
	Name string
	Size int64
	Hash [sha256.Size]byte
	Open func() (io.ReadCloser, error)
}

type PortableMediaPlan struct {
	Name     string   `json:"file"`
	Size     int64    `json:"bytes,omitempty"`
	Status   string   `json:"status"`
	Metadata Metadata `json:"-"`
	info     os.FileInfo
}

// Revision is a stat fingerprint for preflight comparison, not content auth.
// Included media marked for reuse is also compared by its complete digest.
func (p PortableMediaPlan) Revision() string {
	if p.info == nil {
		return ""
	}
	return strconv.FormatInt(p.info.ModTime().UnixNano(), 10)
}

func (c *Catalog) WritePortableMedia(ctx context.Context, name string, destination io.Writer, limit int64) (int64, error) {
	if _, err := PortableMediaName(name); err != nil {
		return 0, err
	}
	item, file, before, err := c.open(name)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if item.SizeBytes > limit {
		return 0, ErrTooLarge
	}
	if err := c.validateOpened(ctx, &item, file, before); err != nil {
		return 0, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return 0, ErrChanged
	}
	copied, err := copyPortable(ctx, destination, file, item.SizeBytes)
	after, statErr := file.Stat()
	if err != nil || statErr != nil || copied != item.SizeBytes || !sameRevision(before, after) {
		return 0, ErrChanged
	}
	return copied, nil
}

// PlanPortableMedia checks flat, case-insensitive collisions even on Linux.
// Local dependencies do not receive bytes from the package.
func (c *Catalog) PlanPortableMedia(ctx context.Context, media []PortableMedia, dependencies []string) ([]PortableMediaPlan, error) {
	directory, err := c.root.Open(".")
	if err != nil {
		return nil, ErrDirectory
	}
	defer directory.Close()
	entries, err := directory.ReadDir(MaxDirectoryEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > MaxDirectoryEntries {
		return nil, ErrQuota
	}
	existing := make(map[string][]string, len(entries))
	var usedBytes int64
	var usedFiles int
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		existing[strings.ToLower(name)] = append(existing[strings.ToLower(name)], name)
		info, err := c.root.Lstat(name)
		if err != nil {
			return nil, ErrDirectory
		}
		if info.Mode().IsRegular() && name != optimizationIndex {
			usedBytes += min(info.Size(), MaxDirectoryBytes+1)
			usedFiles++
		}
	}
	plans := make([]PortableMediaPlan, 0, len(media)+len(dependencies))
	for _, item := range media {
		plan := PortableMediaPlan{Name: item.Name, Size: item.Size, Status: "conflict"}
		matches := existing[strings.ToLower(item.Name)]
		switch {
		case len(matches) == 0:
			plan.Status = "add"
			usedBytes += item.Size
			usedFiles++
		case len(matches) == 1 && matches[0] == item.Name:
			current, file, before, openErr := c.open(item.Name)
			if openErr == nil {
				if current.SizeBytes == item.Size {
					hash := sha256.New()
					n, copyErr := copyPortable(ctx, hash, file, item.Size)
					after, statErr := file.Stat()
					if copyErr == nil && statErr == nil && n == item.Size && sameRevision(before, after) && bytes.Equal(hash.Sum(nil), item.Hash[:]) {
						plan.Status, plan.info = "reuse", after
					}
				}
				file.Close()
			}
		}
		plans = append(plans, plan)
	}
	if (usedBytes > MaxDirectoryBytes || usedFiles > MaxEntries) && hasNewPortableMedia(plans) {
		return nil, ErrQuota
	}
	for _, name := range dependencies {
		plan := PortableMediaPlan{Name: name, Status: "missing"}
		matches := existing[strings.ToLower(name)]
		if len(matches) > 0 {
			plan.Status = "conflict"
		}
		if len(matches) == 1 && matches[0] == name {
			item, file, before, openErr := c.open(name)
			if openErr == nil {
				if c.validateOpened(ctx, &item, file, before) == nil {
					plan.Size, plan.Status, plan.info = item.SizeBytes, "local", before
					plan.Metadata = item
				}
				file.Close()
			}
		}
		plans = append(plans, plan)
	}
	return plans, ctx.Err()
}

func (c *Catalog) RecheckPortableMedia(plans []PortableMediaPlan) error {
	for _, plan := range plans {
		info, err := c.root.Lstat(plan.Name)
		if plan.Status == "add" {
			if !errors.Is(err, os.ErrNotExist) {
				return ErrChanged
			}
			continue
		}
		if err != nil || plan.info == nil || !info.Mode().IsRegular() || !sameRevision(plan.info, info) {
			return ErrChanged
		}
	}
	return nil
}

// VerifyPortableMedia validates an archive without writing into the catalog.
func VerifyPortableMedia(ctx context.Context, media []PortableMedia) error {
	if len(media) == 0 {
		return nil
	}
	directory, err := os.MkdirTemp("", "streambridge-bundle-media-")
	if err != nil {
		return ErrImportWrite
	}
	defer os.RemoveAll(directory)
	catalog, err := Open(directory)
	if err != nil {
		return err
	}
	defer catalog.Close()
	stage, err := catalog.StagePortableMedia(ctx, NewPortableStageName(), media)
	if err != nil {
		return err
	}
	return stage.Close()
}

func hasNewPortableMedia(plans []PortableMediaPlan) bool {
	for _, plan := range plans {
		if plan.Status == "add" {
			return true
		}
	}
	return false
}

// PortableMediaStage holds validated root-local files. The caller serializes
// publication with configuration writes and owns the recovery record.
type PortableMediaStage struct {
	catalog   *Catalog
	directory string
	files     map[string]os.FileInfo
	names     []string
}

func NewPortableStageName() string { return ".bundle-" + rand.Text() }

func (c *Catalog) StagePortableMedia(ctx context.Context, directory string, media []PortableMedia) (*PortableMediaStage, error) {
	if !ValidPortableStage(directory) {
		return nil, ErrName
	}
	select {
	case importSlots <- struct{}{}:
	default:
		return nil, ErrImportBusy
	}
	stage := &PortableMediaStage{catalog: c, directory: directory, files: make(map[string]os.FileInfo, len(media))}
	if err := c.root.Mkdir(stage.directory, 0700); err != nil {
		<-importSlots
		return nil, ErrImportWrite
	}
	for _, item := range media {
		stage.names = append(stage.names, item.Name)
	}
	for _, item := range media {
		info, err := stage.write(ctx, item)
		if err != nil {
			_ = stage.Close()
			return nil, err
		}
		stage.files[item.Name] = info
	}
	return stage, nil
}

func (stage *PortableMediaStage) write(ctx context.Context, item PortableMedia) (os.FileInfo, error) {
	limit, err := PortableMediaName(item.Name)
	if err != nil || item.Size < 1 || item.Size > limit || item.Open == nil {
		return nil, ErrInvalid
	}
	source, err := item.Open()
	if err != nil {
		return nil, ErrImportRead
	}
	defer source.Close()
	file, err := stage.catalog.root.OpenFile(filepath.Join(stage.directory, item.Name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, ErrImportWrite
	}
	defer file.Close()
	hash := sha256.New()
	n, err := copyPortable(ctx, io.MultiWriter(file, hash), source, item.Size+1)
	if err != nil || n != item.Size || !bytes.Equal(hash.Sum(nil), item.Hash[:]) {
		return nil, ErrImportRead
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, ErrImportWrite
	}
	info, err := file.Stat()
	if err != nil || info.Size() != item.Size {
		return nil, ErrChanged
	}
	kind, mediaType, _ := mediaKind(item.Name)
	metadata := Metadata{File: item.Name, Kind: kind, MediaType: mediaType, SizeBytes: item.Size}
	if err := stage.catalog.validateOpened(ctx, &metadata, file, info); err != nil {
		return nil, err
	}
	if err := file.Sync(); err != nil {
		return nil, ErrImportWrite
	}
	return info, nil
}

func (stage *PortableMediaStage) Publish(ctx context.Context, plans []PortableMediaPlan) error {
	for _, plan := range plans {
		if plan.Status != "add" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := plan.Name
		staged := filepath.Join(stage.directory, name)
		info, err := stage.catalog.root.Lstat(staged)
		if original, ok := stage.files[name]; !ok || err != nil || !info.Mode().IsRegular() || !sameRevision(info, original) {
			return ErrChanged
		}
		if err := stage.catalog.root.Link(staged, name); err != nil {
			if _, statErr := stage.catalog.root.Lstat(name); statErr == nil {
				return ErrExists
			}
			return ErrImportPublish
		}
	}
	return nil
}

// Release drops the in-process import slot while leaving the journaled stage
// available for recovery. Close removes it when there is no journal.
func (stage *PortableMediaStage) Release() { <-importSlots }

func (stage *PortableMediaStage) Close() error {
	defer stage.Release()
	return stage.catalog.DiscardPortableStage(stage.directory, stage.names)
}

func copyPortable(ctx context.Context, to io.Writer, from io.Reader, limit int64) (int64, error) {
	buffer := make([]byte, 32<<10)
	var total int64
	for total < limit {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, readErr := from.Read(buffer[:min(limit-total, int64(len(buffer)))])
		if n > 0 {
			written, err := to.Write(buffer[:n])
			total += int64(written)
			if err != nil {
				return total, err
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil || n == 0 {
			return total, ErrImportRead
		}
	}
	return total, nil
}
