package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"streambridge/internal/overlaydata"
)

var nextAsset atomic.Uint64

// UpdateOverlay atomically replaces a configured dynamic text asset. A
// filename is accepted only when a filter explicitly references it.
func (g *Gateway) UpdateOverlay(filterID, filename string, data []byte) error {
	return g.updateOverlay(filterID, filename, "", data)
}

func (g *Gateway) updateOverlay(filterID, filename, binding string, data []byte) error {
	if len(data) > overlaydata.MaxBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return errors.New("overlay text must be up to 1024 bytes of UTF-8")
	}
	if !filepath.IsLocal(filename) || filepath.Base(filename) != filename || strings.HasPrefix(filename, ".") {
		return errors.New("overlay file must be a local asset name")
	}
	if strings.EqualFold(filepath.Ext(filename), ".json") {
		if _, err := overlaydata.Parse(data); err != nil {
			return err
		}
	}
	// A slow sync to flash should not block monitoring, recordings or reloads.
	g.overlayMu.Lock()
	defer g.overlayMu.Unlock()
	g.mu.Lock()
	allowed := g.acceptsOverlay(filterID, filename, binding)
	g.mu.Unlock()
	if !allowed {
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
	// A reload or shutdown may have retired the binding while writing.
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.acceptsOverlay(filterID, filename, binding) {
		root.Remove(temporary)
		return errors.New("overlay binding retired")
	}
	if err = root.Rename(temporary, filename); err != nil {
		root.Remove(temporary)
		return errors.New("unable to apply overlay text")
	}
	return nil
}

// UpdateVariableOverlay mirrors an editor/API variable into every explicitly
// bound JSON text asset. The selected JSON field is always "value", keeping
// the variable payload opaque and preserving integers without float conversion.
// It updates files synchronously so filter workers can pick them up through
// their existing bounded asset refresh loop without a media restart.
func (g *Gateway) UpdateVariableOverlay(namespace, key string, value json.RawMessage) (int, error) {
	if namespace == "" || key == "" || len(value) == 0 || !json.Valid(value) {
		return 0, errors.New("invalid variable overlay")
	}
	payload, err := json.Marshal(map[string]json.RawMessage{"value": value})
	if err != nil {
		return 0, errors.New("invalid variable overlay")
	}
	binding := namespace + ":" + key
	type assetBinding struct {
		filter string
		file   string
	}
	var bindings []assetBinding
	seen := make(map[string]struct{})
	g.mu.Lock()
	if g.cfg != nil && (g.ctx == nil || g.ctx.Err() == nil) {
		for _, spec := range g.cfg.Filters {
			for _, layer := range spec.AllLayers() {
				if !layer.Disabled && layer.Type == "text" && layer.Data != nil && layer.Data.Variable == binding {
					if _, exists := seen[layer.File]; !exists {
						bindings = append(bindings, assetBinding{filter: spec.ID, file: layer.File})
						seen[layer.File] = struct{}{}
					}
				}
			}
		}
	}
	g.mu.Unlock()
	updated := 0
	var updateErr error
	for _, item := range bindings {
		if err := g.updateOverlay(item.filter, item.file, binding, payload); err != nil {
			updateErr = errors.New("one or more variable overlay files could not be updated")
			continue
		}
		updated++
	}
	return updated, updateErr
}

// VariableOverlayKeys reports the distinct enabled bindings in the active configuration.
func (g *Gateway) VariableOverlayKeys(namespace string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var keys []string
	for _, spec := range g.cfg.Filters {
		for _, layer := range spec.AllLayers() {
			if layer.Disabled || layer.Type != "text" || layer.Data == nil {
				continue
			}
			key, matches := strings.CutPrefix(layer.Data.Variable, namespace+":")
			if _, exists := seen[key]; matches && !exists {
				seen[key] = struct{}{}
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// The caller holds g.mu.
func (g *Gateway) acceptsOverlay(filterID, filename, binding string) bool {
	if g.cfg == nil || g.ctx != nil && g.ctx.Err() != nil {
		return false
	}
	// A JSON file may be referenced from several templates. Direct writes
	// must not bypass a variable binding through a second, unbound layer.
	accepted := false
	for _, spec := range g.cfg.Filters {
		if spec.ID != filterID && (binding != "" || !strings.EqualFold(filepath.Ext(filename), ".json")) {
			continue
		}
		for _, layer := range spec.AllLayers() {
			if layer.Disabled || layer.Type != "text" || !strings.EqualFold(layer.File, filename) {
				continue
			}
			var variable string
			if layer.Data != nil {
				variable = layer.Data.Variable
			}
			if variable != "" && variable != binding {
				return false
			}
			if spec.ID == filterID && layer.File == filename && variable == binding {
				accepted = true
			}
		}
	}
	return accepted
}
