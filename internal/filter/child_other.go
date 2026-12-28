//go:build !lite && !liteweb && !linux && !windows

package filter

import "time"

func childResources(int) (time.Duration, float64) { return -1, 0 }
