//go:build !linux && !windows

package ffmpeginfo

import "time"

func ChildResources(int) (time.Duration, float64) { return -1, 0 }
