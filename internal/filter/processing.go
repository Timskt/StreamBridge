package filter

import "streambridge/internal/media"

// ProcessingStatus contains scalar, safe-to-export diagnostics. Frame counts
// and peaks last for the lifetime of the variant, across encoder restarts.
type ProcessingStatus struct {
	State         string           `json:"state"`
	PID           int              `json:"pid,omitempty"`
	CPUPercent    *float64         `json:"cpu_percent,omitempty"`
	RSSMiB        float64          `json:"rss_mib,omitempty"`
	InputFrames   uint64           `json:"input_frames"`
	OutputFrames  uint64           `json:"output_frames"`
	InputFPS      float64          `json:"input_fps"`
	OutputFPS     float64          `json:"output_fps"`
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
