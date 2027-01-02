//go:build !lite && !liteweb

package assets

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const maxPortableStageFiles = 16

// ValidPortableStage accepts only the basename generated for this operation.
func ValidPortableStage(directory string) bool {
	id, ok := strings.CutPrefix(directory, ".bundle-")
	if !ok || len(id) != 26 {
		return false
	}
	for _, c := range id {
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

func privatePortableStage(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0
}

func (c *Catalog) PortableRootMatches(path string) bool {
	opened, err := c.root.Stat(".")
	if err != nil {
		return false
	}
	actual, err := os.Stat(path)
	return err == nil && os.SameFile(opened, actual)
}

func (c *Catalog) HasPortableStage(directory string) bool {
	if !ValidPortableStage(directory) {
		return false
	}
	info, err := c.root.Lstat(directory)
	return err == nil && info.IsDir() && privatePortableStage(info)
}

// DiscardPortableStage only removes the flat directory of files created by
// this importer. Never recurse into an unexpected directory or follow a link.
func (c *Catalog) DiscardPortableStage(directory string, names []string) error {
	if !ValidPortableStage(directory) {
		return ErrName
	}
	info, err := c.root.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || !privatePortableStage(info) {
		return ErrChanged
	}
	opened, err := c.root.Open(directory)
	if err != nil {
		return ErrChanged
	}
	actual, statErr := opened.Stat()
	entries, readErr := opened.ReadDir(maxPortableStageFiles + 1)
	closeErr := opened.Close()
	if statErr != nil || !os.SameFile(info, actual) || closeErr != nil || readErr != nil && !errors.Is(readErr, io.EOF) || len(entries) > maxPortableStageFiles {
		return ErrChanged
	}
	for _, entry := range entries {
		if _, err := PortableMediaName(entry.Name()); err != nil || !entry.Type().IsRegular() || !slices.Contains(names, entry.Name()) {
			return ErrChanged
		}
	}
	for _, entry := range entries {
		if err := c.root.Remove(filepath.Join(directory, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ErrImportPublish
		}
	}
	if err := c.root.Remove(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrImportPublish
	}
	return nil
}

// RecoverPortableLink verifies the directory entry against the original
// staging link and bytes. No digest-only match can authorize public removal.
// The callback serializes the final identity check with live references.
func (c *Catalog) RecoverPortableLink(ctx context.Context, directory string, item PortableMedia, removeIfUnused func(func() error) error) error {
	if !ValidPortableStage(directory) {
		return ErrName
	}
	limit, err := PortableMediaName(item.Name)
	if err != nil || item.Size < 1 || item.Size > limit {
		return ErrInvalid
	}
	final, err := c.root.Lstat(item.Name)
	if errors.Is(err, os.ErrNotExist) {
		if removeIfUnused != nil {
			return nil
		}
		return ErrChanged
	}
	if err != nil {
		return ErrImportPublish
	}
	if removeIfUnused == nil {
		return c.verifyPortableBytes(ctx, item.Name, item, final)
	}
	info, err := c.root.Lstat(directory)
	if err != nil || !info.IsDir() || !privatePortableStage(info) {
		return ErrChanged
	}
	staged := filepath.Join(directory, item.Name)
	original, err := c.root.Lstat(staged)
	if err != nil || !original.Mode().IsRegular() || !final.Mode().IsRegular() || !os.SameFile(original, final) {
		return ErrChanged
	}
	if err := c.verifyPortableBytes(ctx, staged, item, original); err != nil {
		return err
	}
	return removeIfUnused(func() error {
		after, err := c.root.Lstat(item.Name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !after.Mode().IsRegular() || !sameRevision(after, original) {
			return ErrChanged
		}
		return c.root.Remove(item.Name)
	})
}

func (c *Catalog) verifyPortableBytes(ctx context.Context, name string, item PortableMedia, before os.FileInfo) error {
	if !before.Mode().IsRegular() || before.Size() != item.Size {
		return ErrChanged
	}
	file, err := c.root.Open(name)
	if err != nil {
		return ErrChanged
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !sameRevision(before, opened) {
		return ErrChanged
	}
	hash := sha256.New()
	n, copyErr := copyPortable(ctx, hash, file, item.Size+1)
	if err := ctx.Err(); err != nil {
		return err
	}
	after, statErr := file.Stat()
	if copyErr != nil || n != item.Size || statErr != nil || !sameRevision(opened, after) || item.Hash != [sha256.Size]byte(hash.Sum(nil)) {
		return ErrChanged
	}
	return nil
}
