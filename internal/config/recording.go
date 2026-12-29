package config

import (
	"errors"
	"path/filepath"
)

// RecordingConfig controls optional loop and event recordings for one source.
// Directory is a private root shared by sources. StreamBridge creates one
// subdirectory per source.
type RecordingConfig struct {
	Disabled           bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	Directory          string `yaml:"directory,omitempty" json:"directory"`
	LoopSegmentSeconds int    `yaml:"loop_segment_seconds,omitempty" json:"loop_segment_seconds"`
	PreEventSeconds    int    `yaml:"pre_event_seconds,omitempty" json:"pre_event_seconds"`
	PostEventSeconds   int    `yaml:"post_event_seconds,omitempty" json:"post_event_seconds"`
	RingMaxMiB         int    `yaml:"ring_max_mib,omitempty" json:"ring_max_mib"`
	MaxMiB             int    `yaml:"max_mib,omitempty" json:"max_mib"`
	MaxFiles           int    `yaml:"max_files,omitempty" json:"max_files"`
	RetentionHours     int    `yaml:"retention_hours,omitempty" json:"retention_hours"`
}

// Configured reports whether the saved settings define a recorder that can be
// enabled. A paused recorder keeps its durations and storage limits.
func (r RecordingConfig) Configured() bool {
	return r.LoopSegmentSeconds > 0 || r.PostEventSeconds > 0
}

func (r RecordingConfig) Enabled() bool { return !r.Disabled && r.Configured() }

func (r *RecordingConfig) applyDefaults() {
	if !r.Configured() {
		return
	}
	if r.PostEventSeconds > 0 && r.RingMaxMiB == 0 {
		r.RingMaxMiB = 64
	}
	if r.MaxMiB == 0 {
		r.MaxMiB = 1024
	}
	if r.MaxFiles == 0 {
		r.MaxFiles = 64
	}
}

func (r RecordingConfig) Validate() error {
	configured := r.Directory != "" || r.LoopSegmentSeconds != 0 || r.PreEventSeconds != 0 ||
		r.PostEventSeconds != 0 || r.RingMaxMiB != 0 || r.MaxMiB != 0 || r.MaxFiles != 0 || r.RetentionHours != 0
	if !configured {
		return nil
	}
	if !r.Configured() {
		return errors.New("recording requires a loop segment or event post duration")
	}
	if !filepath.IsAbs(r.Directory) || filepath.Clean(r.Directory) != r.Directory {
		return errors.New("recording directory must be an absolute clean path")
	}
	if r.LoopSegmentSeconds < 0 || r.LoopSegmentSeconds > 86400 || r.PreEventSeconds < 0 || r.PreEventSeconds > 86400 || r.PostEventSeconds < 0 || r.PostEventSeconds > 86400 {
		return errors.New("recording segment and event durations must be 0-86400 seconds")
	}
	if r.RingMaxMiB < 0 || r.RingMaxMiB > 1024 || r.MaxMiB < 1 || r.MaxMiB > 1<<20 || r.MaxFiles < 1 || r.MaxFiles > 100000 || r.RetentionHours < 0 || r.RetentionHours > 87600 {
		return errors.New("recording storage and retention limits are outside supported ranges")
	}
	if r.PostEventSeconds > 0 && r.RingMaxMiB < 1 {
		return errors.New("event recording requires ring_max_mib from 1-1024")
	}
	if r.LoopSegmentSeconds > 0 && r.PostEventSeconds > 0 && r.MaxFiles < 2 {
		return errors.New("loop and event recording together require at least two files")
	}
	return nil
}
