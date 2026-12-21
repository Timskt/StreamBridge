//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"streambridge/internal/config"
)

func Check(spec config.Filter) error {
	if err := config.ValidateFilter(spec); err != nil {
		return err
	}
	path, err := executable()
	if err != nil {
		return err
	}
	if err := encoders.check(path, spec); err != nil {
		return err
	}
	_, err = prepareAssets(spec, true)
	return err
}

func executable() (string, error) {
	name := os.Getenv("STREAMBRIDGE_FFMPEG")
	if name == "" {
		name = "ffmpeg"
	} else if !filepath.IsAbs(name) {
		return "", errors.New("STREAMBRIDGE_FFMPEG must be an absolute path")
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", errors.New("FFmpeg unavailable, set STREAMBRIDGE_FFMPEG or install ffmpeg on PATH")
	}
	return path, nil
}

// Omit the service credentials from the encoder's environment.
func childEnv() []string {
	var env []string
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "ProgramData", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "TZ", "LD_LIBRARY_PATH", "CUDA_VISIBLE_DEVICES"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func fontFile() (string, error) {
	file := os.Getenv("STREAMBRIDGE_FONT")
	if file != "" {
		info, err := os.Stat(file)
		if !filepath.IsAbs(file) || strings.ContainsAny(file, "'\n\r") || err != nil || !info.Mode().IsRegular() {
			return "", errors.New("STREAMBRIDGE_FONT requires an absolute path to a font file")
		}
		return file, nil
	}
	for _, path := range []string{
		filepath.Join(os.Getenv("WINDIR"), "Fonts", "msyh.ttc"),
		filepath.Join(os.Getenv("WINDIR"), "Fonts", "simsun.ttc"),
		"/System/Library/Fonts/PingFang.ttc",
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
		"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
	} {
		if filepath.IsAbs(path) {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return path, nil
			}
		}
	}
	return "", nil // use FFmpeg's default font
}

type textAsset struct {
	source, local string
	previous      []byte
}

type assets struct {
	dir, font string
	root      *os.Root
	dynamic   []textAsset
	nextCheck time.Time
}

func (a *assets) close() {
	if a.root != nil {
		a.root.Close()
	}
	if a.dir != "" {
		os.RemoveAll(a.dir)
	}
}

// The FFmpeg working directory contains only selected, bounded assets under
// generated names. Even literal text never becomes filter syntax or argv.
func prepareAssets(spec config.Filter, checkOnly bool) (*assets, error) {
	a := &assets{}
	for i, layer := range spec.Layers {
		if layer.Disabled {
			continue
		}
		if err := a.prepareLayer(layer, i, checkOnly); err != nil {
			a.close()
			return nil, fmt.Errorf("filter layer %d: %w", i+1, err)
		}
	}
	if checkOnly {
		a.close()
	}
	return a, nil
}

func (a *assets) prepareLayer(layer config.FilterLayer, index int, checkOnly bool) error {
	var err error
	if (layer.Type == "text" || layer.Type == "clock") && a.font == "" {
		a.font, err = fontFile()
		if err != nil {
			return err
		}
	}
	if layer.Type != "image" && layer.Type != "text" {
		return nil
	}
	if layer.File != "" && a.root == nil {
		dir := os.Getenv("STREAMBRIDGE_ASSETS")
		if !filepath.IsAbs(dir) {
			return errors.New("file layers require an absolute STREAMBRIDGE_ASSETS directory")
		}
		a.root, err = os.OpenRoot(dir)
		if err != nil {
			return errors.New("unable to open STREAMBRIDGE_ASSETS directory")
		}
	}
	if !checkOnly && a.dir == "" {
		a.dir, err = os.MkdirTemp("", "streambridge-filter-")
		if err != nil {
			return errors.New("unable to create temporary filter directory")
		}
	}
	local := filepath.Join(a.dir, assetName(index, layer))
	data := []byte(layer.Text)
	switch {
	case layer.Type == "image":
		data, err = a.read(layer.File, 8<<20)
		if err != nil {
			return errors.New("image asset must be a readable regular file up to 8 MiB")
		}
		info, kind, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || (kind == "png") != strings.EqualFold(filepath.Ext(layer.File), ".png") || info.Width > 4096 || info.Height > 4096 {
			return errors.New("image must contain PNG or JPEG data up to 4096x4096 with a matching extension")
		}
		if _, _, err := dimensions(info.Width, info.Height, layer.Width, layer.Height); err != nil {
			return err
		}
	case layer.File != "":
		data, err = a.readText(layer.File)
		if err != nil {
			return err
		}
		a.dynamic = append(a.dynamic, textAsset{source: layer.File, local: local, previous: data})
	}
	if !checkOnly && os.WriteFile(local, data, 0600) != nil {
		return errors.New("unable to stage filter asset")
	}
	return nil
}

func assetName(index int, layer config.FilterLayer) string {
	ext := ".txt"
	if layer.Type == "image" {
		ext = strings.ToLower(filepath.Ext(layer.File))
	}
	return fmt.Sprintf("layer%d%s", index, ext)
}

func (a *assets) read(name string, limit int64) ([]byte, error) {
	info, err := a.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("invalid asset")
	}
	f, err := a.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("oversized asset")
	}
	return data, err
}

func (a *assets) readText(name string) ([]byte, error) {
	data, err := a.read(name, 1024)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(data) == 0) {
		return []byte(" "), nil
	}
	if err != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("text asset must contain up to 1024 bytes of UTF-8 without NUL")
	}
	return data, nil
}

func (a *assets) refresh() error {
	if len(a.dynamic) == 0 || time.Now().Before(a.nextCheck) {
		return nil
	}
	a.nextCheck = time.Now().Add(250 * time.Millisecond)
	for i := range a.dynamic {
		text := &a.dynamic[i]
		data, err := a.readText(text.source)
		if err != nil {
			return err
		}
		if bytes.Equal(data, text.previous) {
			continue
		}
		tmp := text.local + ".tmp"
		if os.WriteFile(tmp, data, 0600) != nil || os.Rename(tmp, text.local) != nil {
			return errors.New("unable to refresh filter text")
		}
		text.previous = data
	}
	return nil
}
