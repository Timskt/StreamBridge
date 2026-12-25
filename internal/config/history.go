package config

import "errors"

// HistoryConfig enables a bounded in-memory incident/time-shift cache for one
// RTSP source. It stores encoded access units only and never writes files.
type HistoryConfig struct {
	Enabled   bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Seconds   int  `yaml:"seconds,omitempty" json:"seconds,omitempty"`
	MaxMiB    int  `yaml:"max_mib,omitempty" json:"max_mib,omitempty"`
	MaxFrames int  `yaml:"max_frames,omitempty" json:"max_frames,omitempty"`
}

func (h HistoryConfig) Validate() error {
	if !h.Enabled {
		if h.Seconds != 0 || h.MaxMiB != 0 || h.MaxFrames != 0 {
			return errors.New("history limits require enabled: true")
		}
		return nil
	}
	if h.Seconds < 1 || h.Seconds > 3600 || h.MaxMiB < 1 || h.MaxMiB > 1024 || h.MaxFrames < 1 || h.MaxFrames > 100000 {
		return errors.New("history requires seconds 1-3600, max_mib 1-1024 and max_frames 1-100000")
	}
	return nil
}
