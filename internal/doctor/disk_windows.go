//go:build windows

package doctor

func diskAvailable(string) (uint64, bool) { return 0, false }
