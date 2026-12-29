package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

const (
	maxBinary   = 96 << 20
	maxExpanded = 128 << 20
)

// Archive paths are used only for comparison. The output file has a fixed
// name chosen by the installer, never a path derived from archive entries.
func unpack(archive *os.File, name string, dst io.Writer) error {
	root := strings.TrimSuffix(strings.TrimSuffix(name, ".zip"), ".tar.gz")
	wanted := root + "/streambridge"
	windows := strings.HasSuffix(name, ".zip")
	if windows {
		wanted += ".exe"
	}
	found := false
	entries := 0
	check := func(entry string, info fs.FileInfo) (bool, error) {
		entries++
		clean := strings.TrimSuffix(entry, "/")
		if entries == 1 && entry == root+"/" && info.IsDir() {
			return false, nil
		}
		if entries > 1024 || clean == root || !fs.ValidPath(clean) || strings.ContainsAny(entry, "\\:") || !strings.HasPrefix(entry, root+"/") {
			return false, fmt.Errorf("invalid release archive path or entry count")
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return false, fmt.Errorf("unexpected release archive entry type")
		}
		if clean != wanted {
			return false, nil
		}
		if found || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxBinary {
			return false, fmt.Errorf("invalid or duplicate release executable")
		}
		found = true
		return true, nil
	}
	var err error
	if windows {
		err = unpackZip(archive, dst, check)
	} else {
		err = unpackTar(archive, dst, check)
	}
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("release archive lacks %s", wanted)
	}
	return nil
}

func unpackZip(archive *os.File, dst io.Writer, check func(string, fs.FileInfo) (bool, error)) error {
	info, err := archive.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(archive, info.Size())
	if err != nil {
		return err
	}
	for _, file := range zr.File {
		take, err := check(file.Name, file.FileInfo())
		if err != nil {
			return err
		}
		if !take {
			continue
		}
		r, err := file.Open()
		if err != nil {
			return err
		}
		n, err := io.Copy(dst, io.LimitReader(r, maxBinary+1))
		r.Close()
		if err != nil {
			return err
		}
		if uint64(n) != file.UncompressedSize64 {
			return fmt.Errorf("invalid executable size")
		}
	}
	return nil
}

func unpackTar(archive *os.File, dst io.Writer, check func(string, fs.FileInfo) (bool, error)) error {
	gz, err := gzip.NewReader(io.NewSectionReader(archive, 0, maxArchive))
	if err != nil {
		return err
	}
	defer gz.Close()
	expanded := &io.LimitedReader{R: gz, N: maxExpanded + 1}
	tr := tar.NewReader(expanded)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return fmt.Errorf("unexpected tar entry type")
		}
		take, err := check(h.Name, h.FileInfo())
		if err != nil {
			return err
		}
		if take {
			if _, err := io.CopyN(dst, tr, h.Size); err != nil {
				return err
			}
		}
	}
	// Read through padding and check the gzip trailer.
	if _, err := io.Copy(io.Discard, expanded); err != nil {
		return err
	}
	if expanded.N == 0 {
		return fmt.Errorf("expanded release archive exceeds size limit")
	}
	return nil
}
