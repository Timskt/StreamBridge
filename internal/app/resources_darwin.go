package app

import "time"

func readProcessResources(status *ResourceStatus) time.Duration {
	return readUnixUsage(status, bytesPerMiB)
}
