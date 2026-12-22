//go:build !lite && !liteweb

package filter

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"

	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
)

// Accept only a local DRM render node. FFmpeg also accepts X11 display names
// and URLs here, which should never be selected by a template.
func vaapiDevice() (string, error) {
	device := cmp.Or(os.Getenv("STREAMBRIDGE_VAAPI_DEVICE"), "/dev/dri/renderD128")
	number, ok := strings.CutPrefix(device, "/dev/dri/renderD")
	if !ok || number == "" || strings.Trim(number, "0123456789") != "" {
		return "", errors.New("STREAMBRIDGE_VAAPI_DEVICE must be /dev/dri/renderD followed by digits")
	}
	return device, nil
}

func checkEncoder(path string, spec config.Filter) error {
	if spec.Encoder == "h264_vaapi" {
		if _, err := vaapiDevice(); err != nil {
			return err
		}
	}
	names, err := ffmpeginfo.VideoEncoders(path)
	if err != nil {
		return err
	}
	encoder := cmp.Or(spec.Encoder, "libx264")
	if !names.Has(encoder) {
		return fmt.Errorf("filter %q requires missing FFmpeg encoder %s", spec.ID, encoder)
	}
	if spec.PlaceholderSeconds > 0 && !names.Has("libx264") {
		return fmt.Errorf("filter %q placeholder_seconds requires missing FFmpeg encoder libx264", spec.ID)
	}
	return nil
}
