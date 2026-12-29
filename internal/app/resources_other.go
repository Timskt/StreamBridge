//go:build !linux && !windows && !darwin

package app

import "time"

func readProcessResources(*ResourceStatus) time.Duration { return -1 }
