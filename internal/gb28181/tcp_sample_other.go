//go:build !linux && !windows && !darwin

package gb28181

import "streambridge/internal/status"

func sampleTCP(uintptr) *status.TCPSample { return nil }
