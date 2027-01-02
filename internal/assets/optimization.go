//go:build !lite && !liteweb

package assets

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	MaxOptimizedBytes         = 128 << 20
	optimizationIndex         = ".streambridge-optimized.json"
	maxOptimizationIndexBytes = 512 << 10
)

var optimizedCopyName = regexp.MustCompile(`^(live-v1-(eco|balanced)-[a-f0-9]{32}[.]mp4|live-v2-((eco|balanced)-g711[au]|low_bandwidth-(mute|g711[au]))-[a-f0-9]{32}[.]mkv)$`)

func IsOptimizedCopyName(name string) bool { return optimizedCopyName.MatchString(name) }

// OptimizedCopy is written only after a generation or reuse verified the bytes.
type OptimizedCopy struct {
	File         string `json:"file"`
	Bytes        int64  `json:"bytes"`
	SourceDigest string `json:"source_digest"`
	Digest       string `json:"digest"`
}

func (copy OptimizedCopy) valid() bool {
	if !IsOptimizedCopyName(copy.File) || copy.Bytes < 1 || copy.Bytes >= MaxOptimizedBytes ||
		len(copy.SourceDigest) != 2*sha256.Size || len(copy.Digest) != 2*sha256.Size ||
		!strings.Contains(copy.File, "-"+copy.SourceDigest[:32]+".") {
		return false
	}
	_, sourceErr := hex.DecodeString(copy.SourceDigest)
	_, digestErr := hex.DecodeString(copy.Digest)
	return sourceErr == nil && digestErr == nil
}

// OptimizationIndex is bounded and read on demand. Callers serialize writes.
// The directory is trusted for local administration and must not be writable
// by untrusted processes. The index is never reachable through asset import.
func (c *Catalog) OptimizationIndex() (map[string]OptimizedCopy, error) {
	info, err := c.root.Lstat(optimizationIndex)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]OptimizedCopy), nil
	}
	if err != nil || !info.Mode().IsRegular() || !privatePortableStage(info) || info.Size() > maxOptimizationIndexBytes {
		return nil, ErrChanged
	}
	file, err := c.root.Open(optimizationIndex)
	if err != nil {
		return nil, ErrChanged
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !sameRevision(info, opened) {
		return nil, ErrChanged
	}
	var index map[string]OptimizedCopy
	decoder := json.NewDecoder(io.LimitReader(file, maxOptimizationIndexBytes+1))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&index) != nil || decoder.Decode(new(any)) != io.EOF || index == nil || len(index) > MaxDirectoryEntries {
		return nil, ErrChanged
	}
	if after, err := file.Stat(); err != nil || !sameRevision(opened, after) {
		return nil, ErrChanged
	}
	for name, copy := range index {
		if name != copy.File || !copy.valid() {
			return nil, ErrChanged
		}
	}
	return index, nil
}

// RecordOptimizedCopy binds a fully verified derivative to the directory.
func (c *Catalog) RecordOptimizedCopy(copy OptimizedCopy, revision FileRevision) error {
	if !copy.valid() || revision.name != copy.File || revision.info == nil || revision.info.Size() != copy.Bytes || c.CheckRevision(revision) != nil {
		return ErrChanged
	}
	index, err := c.OptimizationIndex()
	if err != nil {
		return err
	}
	if index[copy.File] == copy {
		return nil
	}
	for name := range index {
		if _, err := c.root.Lstat(name); errors.Is(err, os.ErrNotExist) {
			delete(index, name)
		}
	}
	index[copy.File] = copy
	data, err := json.Marshal(index)
	if err != nil || len(index) > MaxDirectoryEntries || len(data) > maxOptimizationIndexBytes {
		return ErrQuota
	}
	name := ".streambridge-optimized-" + rand.Text()
	file, err := c.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrImportWrite
	}
	defer c.root.Remove(name)
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if errors.Join(err, file.Close()) != nil {
		return ErrImportWrite
	}
	if c.CheckRevision(revision) != nil {
		return ErrChanged
	}
	if err := c.root.Rename(name, optimizationIndex); err != nil {
		return ErrImportWrite
	}
	return nil
}

// OptimizedUsage only stats media directory entries. The index has its own
// limit. Content verification is a separate action.
func (c *Catalog) OptimizedUsage(ctx context.Context) (Usage, []Metadata) {
	copies := []Metadata{}
	bytes, count, err := c.scanUsage(ctx, "", func(name string, bytes int64) {
		if IsOptimizedCopyName(name) {
			copies = append(copies, Metadata{File: name, Kind: "video", SizeBytes: bytes})
		}
	})
	slices.SortFunc(copies, func(a, b Metadata) int { return strings.Compare(a.File, b.File) })
	return Usage{Bytes: bytes, Entries: count, Complete: err == nil}, copies
}

// OptimizedFingerprint reads a single bounded file without starting ffprobe.
func (c *Catalog) OptimizedFingerprint(ctx context.Context, name string) (string, FileRevision, error) {
	if !IsOptimizedCopyName(name) {
		return "", FileRevision{}, ErrName
	}
	digest, revision, err := c.mediaFingerprint(ctx, name, MaxOptimizedBytes-1)
	if err != nil {
		return "", FileRevision{}, err
	}
	return hex.EncodeToString(digest[:]), revision, nil
}

// mediaFingerprint hashes one regular catalog file without starting a probe.
func (c *Catalog) mediaFingerprint(ctx context.Context, name string, maxBytes int64) ([sha256.Size]byte, FileRevision, error) {
	var digest [sha256.Size]byte
	item, file, before, err := c.open(name)
	if err != nil {
		return digest, FileRevision{}, err
	}
	defer file.Close()
	if item.Kind != "image" && item.Kind != "video" {
		return digest, FileRevision{}, ErrType
	}
	if item.SizeBytes > maxBytes {
		return digest, FileRevision{}, ErrTooLarge
	}
	hash := sha256.New()
	n, err := copyPortable(ctx, hash, file, item.SizeBytes+1)
	if ctx.Err() != nil {
		return digest, FileRevision{}, ctx.Err()
	}
	after, statErr := file.Stat()
	if err != nil || n != item.SizeBytes || statErr != nil || !sameRevision(before, after) {
		return digest, FileRevision{}, ErrChanged
	}
	revision := FileRevision{name, before}
	if err := c.CheckRevision(revision); err != nil {
		return digest, FileRevision{}, err
	}
	hash.Sum(digest[:0])
	return digest, revision, nil
}

// OptimizedIdentity is a token component, not an authorization. It changes
// when a file is changed and rechecked after the content read.
func (rev FileRevision) OptimizedIdentity() string {
	return fmt.Sprintf("%d:%d", rev.info.Size(), rev.info.ModTime().UnixNano())
}

// RemoveOptimizedCopy removes exactly the verified current revision. Call it
// while holding the application reference gate; it performs no media reads.
func (c *Catalog) RemoveOptimizedCopy(revision FileRevision) error {
	if revision.info == nil || !IsOptimizedCopyName(revision.name) {
		return ErrChanged
	}
	return c.remove(revision.name, revision)
}
