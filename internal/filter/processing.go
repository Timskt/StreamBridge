package filter

import (
	"streambridge/internal/enhance"
	"streambridge/internal/media"
)

// ProcessingCounts is the low-cost part of an encoder sample. It does not
// query the operating system, start an encoder, or update its rate cache.
type ProcessingCounts struct {
	State                                          string
	Starts, Input, Output, Skipped, DiscardedVideo uint64
	Queued                                         int
}

// ProcessingStatus contains scalar, safe-to-export diagnostics. Frame counts
// and peaks last for the lifetime of the variant, across encoder restarts.
type ProcessingStatus struct {
	Enhancement   *enhance.Status  `json:"enhancement,omitempty"`
	State         string           `json:"state"`
	PID           int              `json:"pid,omitempty"`
	CPUPercent    *float64         `json:"cpu_percent,omitempty"`
	RSSMiB        float64          `json:"rss_mib,omitempty"`
	InputFrames   uint64           `json:"input_frames"`
	OutputFrames  uint64           `json:"output_frames"`
	InputFPS      float64          `json:"input_fps"`
	OutputFPS     float64          `json:"output_fps"`
	FPSLimit      int              `json:"fps_limit,omitempty"`
	RateSampled   bool             `json:"rate_sampled,omitempty"`
	LatencyMS     int64            `json:"latency_ms"`
	MaxGapMS      int64            `json:"max_gap_ms"`
	Starts        uint64           `json:"starts"`
	Startup       *StartupStatus   `json:"startup,omitempty"`
	InputQueue    media.QueueStats `json:"input_queue,omitzero"`
	Adaptive      bool             `json:"adaptive"`
	SkippedFrames uint64           `json:"skipped_frames"`
}

// StartupStatus describes the latest attempt within the shared rendition.
// Missing durations denote stages that have not completed yet.
type StartupStatus struct {
	KeyframeMS *int64 `json:"keyframe_ms,omitempty"`
	LaunchMS   *int64 `json:"launch_ms,omitempty"`
	OutputMS   *int64 `json:"output_ms,omitempty"`
	TotalMS    *int64 `json:"total_ms,omitempty"`
	PeakMS     int64  `json:"peak_ms"`
}
