//go:build !lite && !liteweb

package filter

import (
	"io"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

var errFLV = ffmpeginfo.ErrFLV

func readVideo(r io.Reader, publish func(media.AccessUnit) error) error {
	return ffmpeginfo.ReadFLV(r, "", publish)
}

func readEncoded(r io.Reader, audio media.Codec, publish func(media.AccessUnit) error) error {
	return ffmpeginfo.ReadFLV(r, audio, publish)
}
