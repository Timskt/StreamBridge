package status

import (
	"sync/atomic"
	"time"
)

var clockOrigin = time.Now()

// Instant stores a monotonic timestamp without allocating a time.Time on
// every frame. Zero denotes an event which has not happened yet.
type Instant struct{ nanos atomic.Int64 }

func (i *Instant) Store(at time.Time) {
	if at.IsZero() {
		i.nanos.Store(0)
		return
	}
	i.nanos.Store(int64(at.Sub(clockOrigin)) + 1)
}

func (i *Instant) Load() time.Time {
	if n := i.nanos.Load(); n != 0 {
		return clockOrigin.Add(time.Duration(n - 1))
	}
	return time.Time{}
}

var nextGeneration atomic.Uint64

// NewGeneration distinguishes counter resets across hot replacements.
func NewGeneration() uint64 { return nextGeneration.Add(1) }

// Snapshot contains the read-only runtime state of the gateway.
type Snapshot struct {
	Running       bool     `json:"running"`
	UptimeSeconds int64    `json:"uptime_seconds,omitempty"`
	Alerts        []Alert  `json:"alerts,omitempty"`
	Sources       []Source `json:"sources"`
}

// Source contains the runtime state of one input and its GB targets.
type Source struct {
	Flow
	ID               string   `json:"id"`
	State            string   `json:"state"`
	Retries          uint64   `json:"retries"`
	LostPackets      uint64   `json:"lost_packets"`
	LastFrameSeconds int64    `json:"last_frame_seconds"`
	Sessions         int      `json:"sessions"`
	Overflows        uint64   `json:"overflows"`
	OversizedFrames  uint64   `json:"oversized_frames,omitempty"`
	KeyframeRequests uint64   `json:"keyframe_requests,omitempty"`
	Targets          []Target `json:"targets"`
}

// Target contains the runtime state of one GB28181 registration.
type Target struct {
	Flow
	ID              string `json:"id"`
	DeviceID        string `json:"device_id"`
	State           string `json:"state"`
	ExpiresIn       int64  `json:"expires_in"`
	Sessions        int    `json:"sessions"`
	LastSentSeconds int64  `json:"last_sent_seconds,omitempty"`
	QueuedFrames    int    `json:"queued_frames,omitempty"`
	FirstFrameWait  int64  `json:"first_frame_wait_seconds,omitempty"`
	FirstVideoMS    int64  `json:"first_video_ms,omitempty"`
	VideoGap        int64  `json:"video_gap_seconds,omitempty"`
	MaxVideoGapMS   int64  `json:"max_video_gap_ms,omitempty"`
}

type Flow struct {
	Generation       uint64  `json:"-"`
	VideoFrames      uint64  `json:"video_frames,omitempty"`
	Bytes            uint64  `json:"bytes,omitempty"`
	PTS90k           int64   `json:"pts_90k,omitempty"`
	FPS              float64 `json:"fps,omitempty"`
	Kbps             float64 `json:"kbps,omitempty"`
	ConnectedSeconds int64   `json:"connected_seconds,omitempty"`
}

type Alert struct {
	Source string `json:"source"`
	Target string `json:"target,omitempty"`
	Device string `json:"device,omitempty"`
	Reason string `json:"reason"`
}
