package app

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

var nextAsset atomic.Uint64

// UpdateOverlay atomically replaces a configured dynamic text asset. A
// filename is accepted only when a filter explicitly references it.
func (g *Gateway) UpdateOverlay(filterID, filename string, data []byte) error {
	if len(data) > 1024 || !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
		return errors.New("overlay text must be up to 1024 bytes of UTF-8")
	}
	if !filepath.IsLocal(filename) || filepath.Base(filename) != filename || strings.HasPrefix(filename, ".") {
		return errors.New("overlay file must be a local asset name")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	valid := false
	for _, spec := range g.cfg.Filters {
		if spec.ID != filterID {
			continue
		}
		for _, layer := range spec.Layers {
			if !layer.Disabled && layer.Type == "text" && layer.File == filename {
				valid = true
				break
			}
		}
	}
	if !valid {
		return errors.New("overlay is not a dynamic text layer in the active configuration")
	}
	dir := os.Getenv("STREAMBRIDGE_ASSETS")
	if !filepath.IsAbs(dir) {
		return errors.New("STREAMBRIDGE_ASSETS must be an absolute asset directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("asset directory is unavailable")
	}
	defer root.Close()
	if info, err := root.Lstat(filename); err == nil {
		if !info.Mode().IsRegular() || info.Size() > 1024 {
			return errors.New("overlay destination is not a regular text asset")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("overlay destination is unavailable")
	}
	temporary := filename + ".streambridge-" + strconv.FormatUint(nextAsset.Add(1), 10)
	f, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("unable to stage overlay text")
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err = errors.Join(writeErr, syncErr, closeErr); err != nil {
		root.Remove(temporary)
		return errors.New("unable to write overlay text")
	}
	if err = root.Rename(temporary, filename); err != nil {
		root.Remove(temporary)
		return errors.New("unable to apply overlay text")
	}
	return nil
}
