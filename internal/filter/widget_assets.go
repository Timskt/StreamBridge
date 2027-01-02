//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"streambridge/internal/config"
)

type widgetFont struct {
	file *os.File
	face font.Face
}

type widgetAsset struct {
	layer       config.FilterLayer
	local       string
	pam         []byte
	painter     *widgetPainter
	previous    widgetVariable
	qr          string
	next        time.Time
	initialized bool
}

func (a *assets) prepareWidget(layers []config.FilterLayer, i int, local string, checkOnly bool) error {
	layer := layers[i]
	var path string
	if !layer.Widget.IsQR() {
		path = a.font
	}
	if layer.Font != "" {
		path, _ = stagedFont(layers, i)
		if checkOnly {
			file, err := a.root.Open(layer.Font)
			if err != nil {
				return errors.New("unable to open widget font asset")
			}
			defer file.Close()
			face, err := openWidgetFace(file, false)
			if err == nil {
				face.Close()
			}
			return err
		}
		path = filepath.Join(a.dir, path)
	}
	face := font.Face(basicfont.Face7x13)
	if path != "" {
		loaded := a.widgetFonts[path]
		if loaded.face == nil {
			file, err := os.Open(path)
			if err != nil {
				return errors.New("unable to open widget font")
			}
			f, err := openWidgetFace(file, layer.Font == "")
			if err != nil {
				file.Close()
				return err
			}
			loaded = widgetFont{file: file, face: f}
			if a.widgetFonts == nil {
				a.widgetFonts = make(map[string]widgetFont)
			}
			a.widgetFonts[path] = loaded
		}
		face = loaded.face
	}
	if checkOnly {
		return nil
	}
	header := fmt.Sprintf("P7\nWIDTH %d\nHEIGHT %d\nDEPTH 4\nMAXVAL 255\nTUPLTYPE RGB_ALPHA\nENDHDR\n", layer.Width, layer.Height)
	pam := make([]byte, len(header)+layer.Width*layer.Height*4)
	copy(pam, header)
	raster := &image.RGBA{Pix: pam[len(header):], Stride: layer.Width * 4, Rect: image.Rect(0, 0, layer.Width, layer.Height)}
	asset := widgetAsset{layer: layer, local: local, pam: pam, painter: newWidgetPainter(raster, face)}
	if layer.Widget.FixedQR() {
		asset.painter.paintQR(layer.Widget.Text)
		return asset.writeRaster()
	}
	a.widgets = append(a.widgets, asset)
	return nil
}

func openWidgetFace(file *os.File, systemFont bool) (font.Face, error) {
	limitMiB := 32
	if systemFont {
		// OS CJK collections can be larger than the upload limit. ReaderAt
		// lets the first face read only the tables it needs.
		limitMiB = 128
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(limitMiB)<<20 {
		return nil, fmt.Errorf("widget font must be a regular file up to %d MiB", limitMiB)
	}
	fonts, err := opentype.ParseCollectionReaderAt(file)
	if err != nil {
		return nil, errors.New("unable to parse widget font")
	}
	f, err := fonts.Font(0)
	if err != nil {
		return nil, errors.New("unable to read the first widget font face")
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 13, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return nil, errors.New("unable to load widget font face")
	}
	metrics := face.Metrics()
	if height, ascent := metrics.Height.Ceil(), metrics.Ascent.Ceil(); height < 1 || height > 32 || ascent < 1 || ascent > 24 {
		face.Close()
		return nil, errors.New("widget font metrics exceed the panel bounds")
	}
	return face, nil
}

func (a *assets) refreshWidgets(processing *Processing, now time.Time) error {
	for i := range a.widgets {
		asset := &a.widgets[i]
		options := asset.layer.Widget
		// Expiration takes effect on the next source frame regardless of the
		// update interval. An unchanged snapshot never writes another file.
		expired := len(asset.previous.json) != 0 && !now.Before(asset.previous.expires)
		if now.Before(asset.next) && !expired {
			continue
		}
		interval := time.Duration(nonzero(options.RefreshMS, 1000)) * time.Millisecond
		current := processing.widgetSnapshot(options.Variable, now)
		asset.next = now.Add(interval)
		if asset.initialized && bytes.Equal(current.json, asset.previous.json) {
			asset.previous = current
			continue
		}
		if options.IsQR() {
			text := widgetQRValue(current.json)
			if asset.initialized && text == asset.qr {
				asset.previous = current
				continue
			}
			asset.qr = text
			asset.painter.paintQR(text)
		} else {
			asset.painter.paint(asset.layer, current.json)
		}
		if err := asset.writeRaster(); err != nil {
			return err
		}
		asset.previous = current
	}
	return nil
}

func (a *widgetAsset) writeRaster() error {
	pending := a.local + ".tmp"
	if os.WriteFile(pending, a.pam, 0600) != nil || replaceWidgetRaster(pending, a.local) != nil {
		return errors.New("unable to update widget raster")
	}
	a.initialized = true
	return nil
}

func replaceWidgetRaster(pending, target string) error {
	err := os.Rename(pending, target)
	if runtime.GOOS != "windows" {
		return err
	}
	// A Windows FFmpeg reader may be opening the previous raster at the
	// same time. Bound retries before stopping the protected branch.
	const sharingViolation = syscall.Errno(32)
	for _, delay := range [...]time.Duration{time.Millisecond, 3 * time.Millisecond} {
		if !errors.Is(err, sharingViolation) {
			break
		}
		time.Sleep(delay)
		err = os.Rename(pending, target)
	}
	return err
}
