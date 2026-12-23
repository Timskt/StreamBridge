//go:build !linux && !windows

package gb28181

func playbackProcessCounters() (rssBytes uint64, handles uint64) {
	return 0, 0
}
