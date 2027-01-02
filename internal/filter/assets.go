//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	assetcatalog "streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/enhance"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/overlaydata"
)

func Check(spec config.Filter) error {
	if err := config.ValidateFilter(spec); err != nil {
		return err
	}
	path, err := executable()
	if err != nil {
		return err
	}
	if err := checkEncoder(path, spec); err != nil {
		return err
	}
	// Verify inactive scenes at configuration time as well. The live encoder
	// stages only the assets needed for the currently selected layers.
	for _, scene := range spec.DirectorScenes {
		for _, layer := range scene.Layers {
			if layer.Type == "video" && !layer.Disabled {
				spec.DirectorAudio = scene.Audio
			}
		}
	}
	spec.Layers = spec.AllLayers()
	_, err = prepareAssets(context.Background(), spec, true)
	return err
}

func executable() (string, error) { return ffmpeginfo.Executable() }
func childEnv() []string          { return ffmpeginfo.ChildEnv() }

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
	source   *textSource
	selector *config.OverlayData
	local    string
	previous []byte
}

// Layers using complementary threshold colors must observe the same value
// throughout a frame, even if the file is replaced during a refresh.
type textSource struct {
	name   string
	raw    []byte
	object overlaydata.Object
}

func (s *textSource) render(selector *config.OverlayData) []byte {
	if selector == nil {
		return s.raw
	}
	return []byte(s.object.Text(selector))
}

type assets struct {
	reference   *enhance.Stats
	dir, font   string
	root        *os.Root
	fontBytes   int64
	sources     map[string]*textSource
	dynamic     []textAsset
	widgets     []widgetAsset
	widgetFonts map[string]widgetFont
	nextCheck   time.Time
	video       *assetcatalog.Metadata
	videoOffset int64 // ticks on the 90 kHz camera clock
	motionPhase int64
}

func (a *assets) videoOrigin() float64 {
	return a.video.VideoStartSeconds + float64(a.videoOffset)/90000
}

func (a *assets) videoRemaining() float64 {
	return a.video.VideoDurationSeconds - float64(a.videoOffset)/90000
}

func (a *assets) close() {
	for _, loaded := range a.widgetFonts {
		loaded.face.Close()
		loaded.file.Close()
	}
	a.widgetFonts = nil
	a.widgets = nil
	if a.root != nil {
		a.root.Close()
	}
	if a.dir != "" {
		if err := os.RemoveAll(a.dir); err != nil {
			slog.Warn("Unable to remove private filter directory")
		}
	}
}

func (a *assets) unlinkCompletedVideo(name string) {
	// The source is never opened here. A decoder may still hold the private
	// copy open at EOF. On platforms that reject unlink in that case, close
	// retries after the child exits. Where unlink succeeds, disk space can
	// still remain in use until that decoder closes its input handle.
	if err := os.Remove(filepath.Join(a.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Debug("Private video staging cleanup deferred until encoder exit")
	}
}

// The FFmpeg working directory contains only selected, bounded assets under
// generated names. Even literal text never becomes filter syntax or argv.
func prepareAssets(ctx context.Context, spec config.Filter, checkOnly bool) (*assets, error) {
	a := &assets{}
	if e := spec.Enhancement; e != nil {
		if err := a.prepareEnhancement(ctx, e, checkOnly); err != nil {
			a.close()
			return nil, err
		}
	}
	if err := a.prepareLayers(ctx, spec, checkOnly); err != nil {
		a.close()
		return nil, err
	}
	mode := sceneAudio(spec)
	if (mode == "asset" || mode == "mix") && (a.video == nil || len(a.video.Audio) == 0) {
		a.close()
		return nil, errors.New("scene audio requires a video asset with an audio track")
	}
	if checkOnly {
		a.close()
	}
	return a, nil
}

func (a *assets) prepareLayers(ctx context.Context, spec config.Filter, checkOnly bool) error {
	for i, layer := range spec.Layers {
		if layer.Disabled {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.prepareLayer(ctx, spec.Layers, i, checkOnly); err != nil {
			return fmt.Errorf("filter layer %d: %w", i+1, err)
		}
	}
	return nil
}

func (a *assets) prepareLayer(ctx context.Context, layers []config.FilterLayer, index int, checkOnly bool) error {
	layer := layers[index]
	var err error
	if (layer.Type == "text" || layer.Type == "clock" || layer.Type == "widget" && !layer.Widget.IsQR()) && layer.Font == "" && a.font == "" {
		a.font, err = fontFile()
		if err != nil {
			return err
		}
	}
	if layer.Type != "image" && layer.Type != "video" && layer.Type != "text" && layer.Type != "widget" && layer.Font == "" {
		return nil
	}
	if (layer.File != "" || layer.Font != "") && a.root == nil {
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
	if layer.Font != "" {
		name, first := stagedFont(layers, index)
		if first {
			if err := a.prepareFont(layer.Font, name, checkOnly); err != nil {
				return err
			}
		}
		if layer.Type == "clock" {
			return nil
		}
	}
	local := filepath.Join(a.dir, assetName(index, layer))
	data := []byte(layer.Text)
	switch {
	case layer.Type == "widget":
		return a.prepareWidget(layers, index, local, checkOnly)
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
	case layer.Type == "video":
		if checkOnly {
			return a.validateVideo(ctx, layer.File, false)
		}
		return a.stageVideo(ctx, layer.File, local)
	case layer.File != "":
		source := a.sources[layer.File]
		if source == nil {
			source = &textSource{name: layer.File}
			if err := a.readText(source); err != nil {
				return err
			}
			if a.sources == nil {
				a.sources = make(map[string]*textSource)
			}
			a.sources[layer.File] = source
		}
		data = source.render(layer.Data)
		a.dynamic = append(a.dynamic, textAsset{source: source, selector: layer.Data, local: local, previous: data})
	}
	if !checkOnly && os.WriteFile(local, data, 0600) != nil {
		return errors.New("unable to stage filter asset")
	}
	return nil
}

// Use a generated filename and stage each distinct font once. CJK collections
// can exceed 18 MiB even when only a few glyphs are rendered.
func stagedFont(layers []config.FilterLayer, index int) (string, bool) {
	name := layers[index].Font
	for i := 0; i <= index; i++ {
		if !layers[i].Disabled && layers[i].Font == name {
			return fmt.Sprintf("font%d%s", i, strings.ToLower(filepath.Ext(name))), i == index
		}
	}
	return "", false
}

func (a *assets) prepareFont(source, name string, checkOnly bool) error {
	const maxFont = 32 << 20
	info, err := a.root.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 12 || info.Size() > maxFont {
		return errors.New("font requires a regular asset up to 32 MiB")
	}
	a.fontBytes += info.Size()
	if a.fontBytes > 64<<20 {
		return errors.New("combined font assets exceed 64 MiB")
	}
	f, err := a.root.Open(source)
	if err != nil {
		return errors.New("cannot open font asset")
	}
	defer f.Close()
	if !validFont(f, info.Size(), strings.HasSuffix(name, ".ttc")) {
		return errors.New("invalid TrueType or OpenType font asset")
	}
	if checkOnly {
		return nil
	}
	out, err := os.OpenFile(filepath.Join(a.dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot stage font asset")
	}
	_, err = io.CopyN(out, f, info.Size())
	if out.Close() != nil || err != nil {
		return errors.New("cannot copy font asset")
	}
	return nil
}

// Verify the first face's sfnt directory before handing a staged copy to
// FreeType. ReadAt leaves the file position at zero for the bounded copy.
func validFont(f *os.File, size int64, collection bool) bool {
	var header [16]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return false
	}
	var offset int64
	if collection {
		if string(header[:4]) != "ttcf" || binary.BigEndian.Uint32(header[8:12]) == 0 {
			return false
		}
		offset = int64(binary.BigEndian.Uint32(header[12:]))
		if _, err := f.ReadAt(header[:], offset); err != nil {
			return false
		}
	}
	switch string(header[:4]) {
	case "\x00\x01\x00\x00", "OTTO", "true":
	default:
		return false
	}
	count := int(binary.BigEndian.Uint16(header[4:6]))
	if count == 0 || count > 256 {
		return false
	}
	tables := make([]byte, count*16)
	if _, err := f.ReadAt(tables, offset+12); err != nil {
		return false
	}
	var head, cmap bool
	for len(tables) > 0 {
		start := int64(binary.BigEndian.Uint32(tables[8:12]))
		length := int64(binary.BigEndian.Uint32(tables[12:16]))
		if start+length > size {
			return false
		}
		switch string(tables[:4]) {
		case "head":
			head = length >= 54
		case "cmap":
			cmap = length >= 4
		}
		tables = tables[16:]
	}
	return head && cmap
}

func assetName(index int, layer config.FilterLayer) string {
	ext := ".txt"
	if layer.Type == "widget" {
		ext = ".pam"
	}
	if layer.Type == "image" || layer.Type == "video" {
		ext = strings.ToLower(filepath.Ext(layer.File))
	}
	return fmt.Sprintf("layer%d%s", index, ext)
}

func (a *assets) validateVideo(ctx context.Context, name string, staged bool) error {
	var catalog *assetcatalog.Catalog
	var err error
	if staged {
		catalog, err = assetcatalog.Open(a.dir)
	} else {
		if a.root == nil {
			return errors.New("video scene layers require a configured local asset directory")
		}
		info, statErr := a.root.Lstat(name)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > assetcatalog.MaxVideoBytes {
			return errors.New("video scene asset must be a regular file up to 256 MiB")
		}
		catalog, err = assetcatalog.FromEnvironment()
	}
	if err != nil {
		return errors.New("video scene media catalog is unavailable")
	}
	defer catalog.Close()
	metadata, err := catalog.ProbeForPlayback(ctx, name)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || metadata.Kind != "video" || !metadata.Validated {
		return errors.New("video scene asset failed bounded local media validation")
	}
	a.video = &metadata
	return nil
}

// stageVideo copies a catalog-validated local file into the encoder's private
// temporary directory without retaining a whole clip in the Go heap.
func (a *assets) stageVideo(ctx context.Context, name, destination string) error {
	info, err := a.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > assetcatalog.MaxVideoBytes {
		return errors.New("video scene asset must be a regular file up to 256 MiB")
	}
	source, err := a.root.Open(name)
	if err != nil {
		return errors.New("video scene asset cannot be opened safely")
	}
	defer source.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("video scene asset cannot be staged")
	}
	copied, copyErr := io.Copy(output, io.LimitReader(source, assetcatalog.MaxVideoBytes+1))
	closeErr := output.Close()
	after, statErr := source.Stat()
	if copyErr != nil || closeErr != nil || statErr != nil || copied != info.Size() || !os.SameFile(info, after) || info.Size() != after.Size() || info.ModTime() != after.ModTime() {
		os.Remove(destination)
		return errors.New("video scene asset changed while staging")
	}
	if after.Size() > assetcatalog.MaxVideoBytes {
		os.Remove(destination)
		return errors.New("video scene asset exceeds 256 MiB")
	}
	return a.validateVideo(ctx, filepath.Base(destination), true)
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

func (a *assets) readText(source *textSource) error {
	data, err := a.read(source.name, overlaydata.MaxBytes)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(data) == 0) {
		data, err = []byte(" "), nil
	}
	if err != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return errors.New("text asset must contain up to 1024 bytes of UTF-8 without NUL")
	}
	if bytes.Equal(data, source.raw) {
		return nil
	}
	source.raw = data
	if strings.EqualFold(filepath.Ext(source.name), ".json") {
		source.object, err = overlaydata.Parse(data)
		if err != nil && len(bytes.TrimSpace(data)) > 0 {
			// An external writer may have been interrupted. Clear the stale
			// reading while the next snapshot is pending, keeping video live.
			slog.Warn("Invalid overlay JSON, hiding data until the next valid update")
		}
	}
	return nil
}

func (a *assets) refresh() error {
	if len(a.dynamic) == 0 || time.Now().Before(a.nextCheck) {
		return nil
	}
	a.nextCheck = time.Now().Add(250 * time.Millisecond)
	for _, source := range a.sources {
		if err := a.readText(source); err != nil {
			return err
		}
	}
	for i := range a.dynamic {
		text := &a.dynamic[i]
		data := text.source.render(text.selector)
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
