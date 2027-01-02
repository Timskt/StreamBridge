//go:build !lite && !liteweb

package assets

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// StageLive stages a local image or video into the worker's private
// directory. Its returned name is generated and can be passed to FFmpeg.
// Validation checks the staged bytes before they become playable.
func (c *Catalog) StageLive(ctx context.Context, file, directory string) (string, Metadata, error) {
	name, meta, _, err := c.StageLiveRevision(ctx, file, directory)
	return name, meta, err
}

// FileRevision identifies the opened file and the revision copied for a job.
type FileRevision struct {
	name string
	info os.FileInfo
}

// StageLiveRevision also returns the revision needed to reject a publication
// if the source is removed, modified or replaced during processing.
func (c *Catalog) StageLiveRevision(ctx context.Context, file, directory string) (string, Metadata, FileRevision, error) {
	return c.stageLiveRevision(ctx, file, directory, nil, nil)
}

// ProgramAsset is the validated metadata and digest of a private video copy.
// A playlist can retain this proof without retaining a file or reserved slot.
type ProgramAsset struct {
	metadata Metadata
	digest   [sha256.Size]byte
}

// ProbeProgramAsset validates a video and records the bytes seen by ffprobe.
// Images only need their usual bounded header validation.
func (c *Catalog) ProbeProgramAsset(ctx context.Context, file string) (Metadata, *ProgramAsset, error) {
	kind, _, _ := mediaKind(file)
	if kind != "video" {
		info, err := c.ProbeForPlayback(ctx, file)
		return info, nil, err
	}
	directory, err := os.MkdirTemp("", "streambridge-asset-probe-")
	if err != nil {
		return Metadata{}, nil, ErrProbeFailed
	}
	defer os.RemoveAll(directory)
	digest := sha256.New()
	_, meta, revision, err := c.stageLiveRevision(ctx, file, directory, digest, nil)
	if err != nil {
		return meta, nil, err
	}
	c.cacheVideo(file, revision.info, meta)
	proof := &ProgramAsset{metadata: meta, digest: [sha256.Size]byte(digest.Sum(nil))}
	proof.metadata.Audio = slices.Clone(meta.Audio)
	return meta, proof, nil
}

// StageProgramAsset still copies through the controlled root. It can reuse
// a probe only when the exact private bytes and demuxer match. Any changed
// bytes are validated on the staged copy before being passed to the encoder.
func (c *Catalog) StageProgramAsset(ctx context.Context, file, directory string, known *ProgramAsset) (string, Metadata, error) {
	name, meta, _, err := c.stageLiveRevision(ctx, file, directory, nil, known)
	return name, meta, err
}

// mirror can hash the validated private copy without another disk pass.
func (c *Catalog) stageLiveRevision(ctx context.Context, file, directory string, mirror io.Writer, known *ProgramAsset) (string, Metadata, FileRevision, error) {
	item, source, before, err := c.open(file)
	if err != nil {
		return "", item, FileRevision{}, err
	}
	defer source.Close()
	if item.Kind != "image" && item.Kind != "video" {
		return "", item, FileRevision{}, ErrType
	}
	name := "input" + strings.ToLower(filepath.Ext(file))
	destination := filepath.Join(directory, name)
	var reader io.Reader = source
	if mirror != nil {
		reader = io.TeeReader(source, mirror)
	}
	stage := func(ctx context.Context) error {
		if err := copyExactFile(ctx, reader, destination, item.SizeBytes); err != nil {
			return err
		}
		after, err := source.Stat()
		if err != nil || !sameRevision(before, after) {
			return ErrChanged
		}
		return nil
	}
	if known != nil && item.File == known.metadata.File && item.SizeBytes == known.metadata.SizeBytes {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ProbeTimeoutSeconds*time.Second)
		defer cancel()
		digest := sha256.New()
		reader = io.TeeReader(reader, digest)
		if err := stage(ctx); err != nil {
			return "", item, FileRevision{}, probeContextError(ctx, err)
		}
		if [sha256.Size]byte(digest.Sum(nil)) == known.digest {
			item = known.metadata
			item.Audio = slices.Clone(item.Audio)
			return name, item, FileRevision{file, before}, nil
		}
		stage = nil // the changed private copy still needs a fresh probe
	}
	if item.Kind == "video" {
		err = inspectStagedVideo(ctx, &item, directory, name, true, stage)
	} else if err = stage(ctx); err == nil {
		local, openErr := os.Open(destination)
		if openErr != nil {
			err = ErrProbeFailed
		} else {
			err = inspectNonVideo(&item, local)
			local.Close()
		}
	}
	if err != nil {
		return "", item, FileRevision{}, err
	}
	return name, item, FileRevision{file, before}, nil
}

// CheckRevision verifies that the catalog still names the staged revision.
func (c *Catalog) CheckRevision(revision FileRevision) error {
	if revision.info == nil {
		return ErrChanged
	}
	info, err := c.root.Lstat(revision.name)
	if err != nil || !info.Mode().IsRegular() || !sameRevision(revision.info, info) {
		return ErrChanged
	}
	return nil
}
