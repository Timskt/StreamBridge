//go:build !linux && !windows

package app

func readProcessResources(*ResourceStatus) {}
