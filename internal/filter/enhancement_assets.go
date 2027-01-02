//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	assetcatalog "streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/enhance"
)

func (a *assets) prepareEnhancement(ctx context.Context, e *config.Enhancement, checkOnly bool) error {
	if e.ReferenceFile != "" {
		catalog, err := assetcatalog.FromEnvironment()
		if err != nil {
			return errors.New("enhancement reference requires the asset directory")
		}
		data, item, err := catalog.ReadImage(ctx, e.ReferenceFile)
		catalog.Close()
		if err != nil || item.Width < config.MeterWidth || item.Height < config.MeterHeight || item.Width > 1280 || item.Height > 1280 || item.Width*item.Height > 1280*720 {
			return errors.New("reference must be a local PNG/JPEG from 64x36 up to 921600 pixels, neither side above 1280")
		}
		picture, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return errors.New("cannot decode enhancement reference")
		}
		summary := enhance.ReferenceImage(picture, e.MeterMask())
		a.reference = &summary
	}
	if e.Model == "" || staticStrength(e) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.stageModel(e.Model); err != nil {
		return err
	}
	if !checkOnly {
		return nil
	}
	// Verify the backend and model together on one synthetic frame. A binary
	// may advertise the filter but lack the corresponding native backend.
	path, err := executable()
	if err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, path, "-nostdin", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", "color=size=64x64:rate=1:duration=1", "-vf", modelGraph(e.Model, 64, 64), "-frames:v", "1", "-f", "null", "-")
	cmd.Dir, cmd.Env = a.dir, childEnv()
	if cmd.Run() != nil {
		return errors.New("FFmpeg native model failed the 64x64 input probe")
	}
	return nil
}

// Models are installed by the operator in a separate, trusted root. They
// cannot be uploaded, selected by path, or replaced through the asset API.
func (a *assets) stageModel(model string) error {
	rootPath := os.Getenv("STREAMBRIDGE_MODELS")
	if !filepath.IsAbs(rootPath) || model != "lowlight" && model != "sr2x" {
		return errors.New("enhancement model requires an absolute STREAMBRIDGE_MODELS directory and a known model")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return errors.New("cannot open STREAMBRIDGE_MODELS")
	}
	defer root.Close()
	name := model + ".model"
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 16 || info.Size() > 32<<20 {
		return errors.New("enhancement requires a regular native model up to 32 MiB")
	}
	file, err := root.Open(name)
	if err != nil {
		return errors.New("cannot open enhancement model")
	}
	defer file.Close()
	if a.dir == "" {
		a.dir, err = os.MkdirTemp("", "streambridge-filter-")
		if err != nil {
			return errors.New("cannot create private model directory")
		}
	}
	out, err := os.OpenFile(filepath.Join(a.dir, "selected.model"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot stage enhancement model")
	}
	_, err = io.CopyN(out, file, info.Size())
	closed := out.Close()
	after, statErr := file.Stat()
	if err != nil || closed != nil || statErr != nil || !os.SameFile(info, after) || info.Size() != after.Size() || info.ModTime() != after.ModTime() {
		return errors.New("enhancement model changed during staging")
	}
	return nil
}

func modelGraph(model string, width, height int) string {
	processing := "format=rgb24,dnn_processing=dnn_backend=native:model=selected.model:input=x:output=y:async=0"
	if model == "sr2x" {
		processing = "format=yuv420p,sr=dnn_backend=native:model=selected.model:input=x:output=y:scale_factor=2"
	}
	// Keep all downstream crop, zone and layer coordinates in source space.
	return fmt.Sprintf("%s,scale=%d:%d:flags=area,format=yuv420p", processing, width, height)
}
