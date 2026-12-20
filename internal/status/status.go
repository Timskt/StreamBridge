package status

// Snapshot contains the read-only runtime state of the gateway.
type Snapshot struct {
	Running bool     `json:"running"`
	Sources []Source `json:"sources"`
}

// Source contains the runtime state of one input and its GB targets.
type Source struct {
	ID               string   `json:"id"`
	State            string   `json:"state"`
	Retries          uint64   `json:"retries"`
	LostPackets      uint64   `json:"lost_packets"`
	LastFrameSeconds int64    `json:"last_frame_seconds"`
	Sessions         int      `json:"sessions"`
	Overflows        uint64   `json:"overflows"`
	OversizedFrames  uint64   `json:"oversized_frames,omitempty"`
	Targets          []Target `json:"targets"`
}

// Target contains the runtime state of one GB28181 registration.
type Target struct {
	ID              string `json:"id"`
	DeviceID        string `json:"device_id"`
	State           string `json:"state"`
	ExpiresIn       int64  `json:"expires_in"`
	Sessions        int    `json:"sessions"`
	VideoFrames     uint64 `json:"video_frames,omitempty"`
	LastSentSeconds int64  `json:"last_sent_seconds,omitempty"`
	QueuedFrames    int    `json:"queued_frames,omitempty"`
}
