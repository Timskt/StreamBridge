package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func (o Options) validatePackage(tag string) error {
	if o.Package == "" {
		if o.Checksums != "" {
			return errors.New("--checksums requires --package")
		}
		return nil
	}
	if tag != "" && tag != "latest" && !releaseTag.MatchString(tag) {
		return errors.New("expected a v-prefixed release tag")
	}
	if o.RequireProvenance && !releaseTag.MatchString(tag) {
		return errors.New("a local package checked with --require-provenance requires an explicit --tag")
	}
	return nil
}

func stagePackage(ctx context.Context, options Options, name string, dst io.Writer) error {
	if filepath.Base(options.Package) != name {
		return errors.New("local package name does not match this platform and edition")
	}
	sums := options.Checksums
	if sums == "" {
		sums = filepath.Join(filepath.Dir(options.Package), "SHA256SUMS")
	}
	const manifestLimit = 256 << 10
	manifest, err := openPackageFile(sums, manifestLimit)
	if err != nil {
		return errors.New("unable to open local checksum manifest")
	}
	data, err := io.ReadAll(io.LimitReader(manifest, manifestLimit+1))
	if err = errors.Join(err, manifest.Close()); err != nil || len(data) > manifestLimit {
		return errors.New("unable to read bounded local checksum manifest")
	}
	want, err := checksum(string(data), name)
	if err != nil {
		return err
	}
	file, err := openPackageFile(options.Package, maxArchive)
	if err != nil {
		return errors.New("unable to open local release archive")
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(packageReader{ctx, file}, maxArchive+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("unable to stage local release archive")
	}
	if n > maxArchive || !bytes.Equal(hash.Sum(nil), want) {
		return errors.New("SHA-256 mismatch or size limit exceeded for local release archive")
	}
	return ctx.Err()
}

func openPackageFile(path string, limit int64) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		return nil, errors.New("invalid release input file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != info.Size() {
		file.Close()
		return nil, errors.New("release input file changed while opening")
	}
	return file, nil
}

type packageReader struct {
	context.Context
	file *os.File
}

func (r packageReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(p)
}
