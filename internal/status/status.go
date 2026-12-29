package status

import (
	"sync/atomic"
	"time"

	"streambridge/internal/media"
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
	Playbacks        []Playback `json:"playbacks,omitempty"`
	UnmatchedInvites uint64     `json:"unmatched_invites,omitempty"`
	OversizedInvites uint64     `json:"oversized_invites,omitempty"`
	ReceivedACKs     uint64     `json:"received_acks,omitempty"`
	Running          bool       `json:"running"`
	UptimeSeconds    int64      `json:"uptime_seconds,omitempty"`
	HealthScore      int        `json:"health_score,omitempty"`
	Alerts           []Alert    `json:"alerts,omitempty"`
	Sources          []Source   `json:"sources"`
}

type Video struct {
	CodecParameter string `json:"codec_parameter,omitempty"`
	Codec          string `json:"video_codec,omitempty"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	Profile        uint8  `json:"profile_idc,omitempty"`
	Level          uint8  `json:"level_idc,omitempty"`
	Depth          uint32 `json:"bit_depth,omitempty"`
	GOP            uint64 `json:"gop_frames,omitempty"`
}

// Source contains the runtime state of one input and its GB targets.
type Source struct {
	Flow
	Video
	UsingBackup                   bool             `json:"using_backup,omitempty"`
	MaxInputGapMS                 int64            `json:"max_input_gap_ms,omitempty"`
	ID                            string           `json:"id"`
	State                         string           `json:"state"`
	Retries                       uint64           `json:"retries"`
	LostPackets                   uint64           `json:"lost_packets"`
	PrimaryProbeAttempts          uint64           `json:"primary_probe_attempts,omitempty"`
	PrimaryProbeFailures          uint64           `json:"primary_probe_failures,omitempty"`
	PrimaryProbeLastAttemptUnixMS int64            `json:"primary_probe_last_attempt_unix_ms,omitempty"`
	PrimaryProbeLastSuccessUnixMS int64            `json:"primary_probe_last_success_unix_ms,omitempty"`
	LastFrameSeconds              int64            `json:"last_frame_seconds"`
	Sessions                      int              `json:"sessions"`
	Overflows                     uint64           `json:"overflows"`
	PSQueue                       media.QueueStats `json:"ps_queue,omitzero"`
	AUQueue                       media.QueueStats `json:"au_queue,omitzero"`
	OversizedFrames               uint64           `json:"oversized_frames,omitempty"`
	OversizedAccessUnits          uint64           `json:"oversized_access_units,omitempty"`
	HistoryFrames                 int              `json:"history_frames,omitempty"`
	HistoryBytes                  int              `json:"history_bytes,omitempty"`
	HistoryVideo                  int              `json:"history_video,omitempty"`
	HistoryAudio                  int              `json:"history_audio,omitempty"`
	HistoryKeyframes              int              `json:"history_keyframes,omitempty"`
	KeyframeRequests              uint64           `json:"keyframe_requests,omitempty"`
	KeyframeFullRounds            uint64           `json:"keyframe_full_rounds,omitempty"`
	KeyframeWriteErrors           uint64           `json:"keyframe_write_errors,omitempty"`
	KeyframeRetries               uint64           `json:"keyframe_retries,omitempty"`
	Targets                       []Target         `json:"targets"`
	VirtualChannels               []VirtualChannel `json:"virtual_channels,omitempty"`
}

type VirtualChannel struct {
	Disabled     bool     `json:"disabled,omitempty"`
	ID           string   `json:"id"`
	Name         string   `json:"name,omitempty"`
	ChannelID    string   `json:"channel_id,omitempty"`
	Filter       string   `json:"filter,omitempty"`
	X            int      `json:"x"`
	Y            int      `json:"y"`
	Width        int      `json:"width"`
	Height       int      `json:"height"`
	OutputWidth  int      `json:"output_width,omitempty"`
	OutputHeight int      `json:"output_height,omitempty"`
	Active       bool     `json:"active"`
	Sessions     int      `json:"sessions,omitempty"`
	PTS90k       int64    `json:"pts_90k,omitempty"`
	Recording    bool     `json:"recording_enabled"`
	Targets      []Target `json:"targets,omitempty"`
}

// Target contains the runtime state of one GB28181 registration.
type Target struct {
	Flow
	VirtualChannels []string `json:"virtual_channels,omitempty"`
	Invites         uint64   `json:"invites,omitempty"`
	Accepted        uint64   `json:"accepted_invites,omitempty"`
	Rejected        uint64   `json:"rejected_invites,omitempty"`
	LastRejection   string   `json:"last_rejection,omitempty"`
	LastRejectUnix  int64    `json:"last_reject_unix,omitempty"`
	PendingACKs     int      `json:"pending_acks,omitempty"`
	Confirmed       uint64   `json:"confirmed_calls,omitempty"`
	ACKTimeouts     uint64   `json:"ack_timeouts,omitempty"`
	MediaErrors     uint64   `json:"media_errors,omitempty"`
	Filter          string   `json:"filter,omitempty"`
	FilterFPS       int      `json:"filter_fps,omitempty"`
	ID              string   `json:"id"`
	DeviceID        string   `json:"device_id"`
	State           string   `json:"state"`
	ExpiresIn       int64    `json:"expires_in"`
	Sessions        int      `json:"sessions"`
	LastSentSeconds int64    `json:"last_sent_seconds,omitempty"`
	QueuedFrames    int      `json:"queued_frames,omitempty"`
	QueuePeakFrames int      `json:"queue_peak_frames,omitempty"`
	TCPWriteMS      int64    `json:"tcp_write_ms,omitempty"`
	MaxTCPWriteMS   int64    `json:"max_tcp_write_ms,omitempty"`
	TCPSlowWrites   uint64   `json:"tcp_slow_writes,omitempty"`
	FirstFrameWait  int64    `json:"first_frame_wait_seconds,omitempty"`
	FirstVideoMS    int64    `json:"first_video_ms,omitempty"`
	VideoGap        int64    `json:"video_gap_seconds,omitempty"`
	MaxVideoGapMS   int64    `json:"max_video_gap_ms,omitempty"`
}

// RegistrationReady reports whether this target meets its current registration
// requirement. A target intentionally offline has no active lease to check.
func (t Target) RegistrationReady() bool {
	switch t.State {
	case "registered", "scheduled", "disabled":
		return true
	default:
		return false
	}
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
