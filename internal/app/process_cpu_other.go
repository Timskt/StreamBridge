//go:build !linux && !windows && !darwin

package app

import "time"

func processCPUTime() time.Duration { return -1 }
