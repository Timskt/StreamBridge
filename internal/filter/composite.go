//go:build !lite && !liteweb

package filter

import (
	"io"

	"streambridge/internal/media"
)

// Reserve lets a composite share the same admission queue as renditions.
// A nil channel means immediate admission. Call release exactly once, even
// when a queued request is withdrawn before admission.
func (l *Limiter) Reserve() (<-chan struct{}, func()) { return l.reserve() }

// Reuse the trusted executable, restricted child environment and timestamped
// FLV reader for multi-camera workers.
func Executable() (string, error) { return executable() }
func ChildEnv() []string          { return childEnv() }
func ReadVideo(r io.Reader, publish func(media.AccessUnit) error) error {
	return readVideo(r, publish)
}

// VideoDimensions validates SPS changes, including those carried between
// random access points. The first picture passes zero prior dimensions.
func VideoDimensions(u media.AccessUnit, width, height int) (int, int, error) {
	info, err := inspect(u, videoInfo{codec: u.Codec, width: width, height: height})
	return info.width, info.height, err
}
