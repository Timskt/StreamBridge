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
	MediaWindow      *MediaWindow     `json:"media_window,omitempty"`
	EncodingSamples  []EncodingSample `json:"-"`
	Playbacks        []Playback       `json:"playbacks,omitempty"`
	UnmatchedInvites uint64           `json:"unmatched_invites,omitempty"`
	OversizedInvites uint64           `json:"oversized_invites,omitempty"`
	ReceivedACKs     uint64           `json:"received_acks,omitempty"`
	Running          bool             `json:"running"`
	UptimeSeconds    int64            `json:"uptime_seconds,omitempty"`
	HealthScore      int              `json:"health_score,omitempty"`
	Alerts           []Alert          `json:"alerts,omitempty"`
	Sources          []Source         `json:"sources"`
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
	Connection                    time.Time        `json:"-"`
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
	VirtualProgram                *VirtualProgram  `json:"virtual_program,omitempty"`
}

// VirtualProgram identifies playlist entries by their one-based configuration
// index. Filenames, asset paths and encoder arguments stay out of snapshots.
type VirtualProgram struct {
	ProgressCheckpoint string               `json:"progress_checkpoint,omitempty"`
	ProgressRestored   bool                 `json:"progress_restored,omitempty"`
	ControlRevision    string               `json:"control_revision,omitempty"`
	ControlLock        *ProgramLock         `json:"control_lock,omitempty"`
	Clock              string               `json:"clock,omitempty"`
	LiveSource         string               `json:"live_source,omitempty"`
	VideoMode          string               `json:"video_mode,omitempty"`
	VideoCodec         string               `json:"video_codec,omitempty"`
	CopyStarts         uint64               `json:"copy_starts,omitempty"`
	Viewers            int                  `json:"viewers,omitempty"`
	ReservedViewers    int                  `json:"reserved_viewers,omitempty"`
	ItemIndex          int                  `json:"item_index"`
	Inserting          bool                 `json:"inserting,omitempty"`
	ReturnItemIndex    int                  `json:"return_item_index,omitempty"`
	ReturnPaused       bool                 `json:"return_paused,omitempty"`
	PositionMS         int64                `json:"position_ms"`
	ItemPositionMS     int64                `json:"item_position_ms"`
	ItemDurationMS     int64                `json:"item_duration_ms"`
	CycleMS            int64                `json:"cycle_ms"`
	SkippedItems       uint64               `json:"skipped_items"`
	EncoderPID         int                  `json:"encoder_pid,omitempty"`
	EncoderStarts      uint64               `json:"encoder_starts"`
	Paused             bool                 `json:"paused"`
	Backup             bool                 `json:"backup"`
	AutoBackup         bool                 `json:"auto_backup,omitempty"`
	LastAirtime        *ProgramAirtime      `json:"last_airtime,omitempty"`
	NextChangeAt       string               `json:"next_change_at,omitempty"`
	EligibleItems      *int                 `json:"eligible_items,omitempty"`
	ConditionBlocked   []int                `json:"condition_blocked,omitempty"`
	RateLimits         []VirtualProgramRate `json:"rate_limits,omitempty"`
	Pending            bool                 `json:"pending"`
}

// ProgramAirtime measures a scheduled file opening until the first complete
// random-access picture is published locally. It excludes network and viewer
// buffering. StageMS includes validation of the private copy.
type ProgramAirtime struct {
	At          string `json:"at"`
	ItemIndex   int    `json:"item_index"`
	WakeMS      int64  `json:"wake_ms"`
	AdmissionMS int64  `json:"admission_ms"`
	SelectionMS int64  `json:"selection_ms"`
	StageMS     int64  `json:"stage_ms"`
	EncodeMS    int64  `json:"encode_ms"`
	TotalMS     int64  `json:"total_ms"`
}

type VirtualProgramRate struct {
	ItemIndex       int    `json:"item_index"`
	Starts          int    `json:"starts"`
	Limit           int    `json:"limit"`
	NextAvailableAt string `json:"next_available_at,omitempty"`
}

type ProgramLock struct {
	ExpiresAt   string `json:"expires_at"`
	RemainingMS int64  `json:"remaining_ms"`
	Owned       bool   `json:"owned"`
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

// GBSignaling counts complete SIP exchanges for a single target generation.
// Retransmissions, Digest challenges and individual Catalog pages are not
// separate successes. Published values are immutable across status samples.
type GBSignaling struct {
	Registrations        uint64 `json:"registrations,omitempty"`
	RegistrationFailures uint64 `json:"registration_failures,omitempty"`
	Keepalives           uint64 `json:"keepalives,omitempty"`
	KeepaliveFailures    uint64 `json:"keepalive_failures,omitempty"`
	LastKeepaliveUnix    int64  `json:"last_keepalive_unix,omitempty"`
	CatalogQueries       uint64 `json:"catalog_queries,omitempty"`
	CatalogResponses     uint64 `json:"catalog_responses,omitempty"`
	CatalogFailures      uint64 `json:"catalog_failures,omitempty"`
}

// Target contains the runtime state of one GB28181 registration.
type Target struct {
	Flow
	GBPlaybackPolicy
	PlaybackSample     PlaybackSample `json:"-"`
	VirtualChannels    []string       `json:"virtual_channels,omitempty"`
	Signaling          *GBSignaling   `json:"signaling,omitempty"`
	Invites            uint64         `json:"invites,omitempty"`
	Accepted           uint64         `json:"accepted_invites,omitempty"`
	Rejected           uint64         `json:"rejected_invites,omitempty"`
	LastRejection      string         `json:"last_rejection,omitempty"`
	LastRejectUnix     int64          `json:"last_reject_unix,omitempty"`
	PendingACKs        int            `json:"pending_acks,omitempty"`
	AwaitingFirstVideo int            `json:"awaiting_first_video,omitempty"`
	Confirmed          uint64         `json:"confirmed_calls,omitempty"`
	ACKTimeouts        uint64         `json:"ack_timeouts,omitempty"`
	MediaErrors        uint64         `json:"media_errors,omitempty"`
	Filter             string         `json:"filter,omitempty"`
	FilterFPS          int            `json:"filter_fps,omitempty"`
	ID                 string         `json:"id"`
	DeviceID           string         `json:"device_id"`
	State              string         `json:"state"`
	ExpiresIn          int64          `json:"expires_in"`
	Sessions           int            `json:"sessions"`
	LastSentSeconds    int64          `json:"last_sent_seconds,omitempty"`
	QueuedFrames       int            `json:"queued_frames,omitempty"`
	QueuePeakFrames    int            `json:"queue_peak_frames,omitempty"`
	TCPWriteMS         int64          `json:"tcp_write_ms,omitempty"`
	MaxTCPWriteMS      int64          `json:"max_tcp_write_ms,omitempty"`
	TCPSlowWrites      uint64         `json:"tcp_slow_writes,omitempty"`
	FirstFrameWait     int64          `json:"first_frame_wait_seconds,omitempty"`
	FirstVideoMS       int64          `json:"first_video_ms,omitempty"`
	VideoGap           int64          `json:"video_gap_seconds,omitempty"`
	MaxVideoGapMS      int64          `json:"max_video_gap_ms,omitempty"`
}

// GBPlaybackPolicy is independent of registration and its schedule.
type GBPlaybackPolicy struct {
	PlaybackRevision      uint64 `json:"playback_revision,omitempty"`
	PlaybackOverride      string `json:"playback_override,omitempty"`
	PlaybackPausedDefault bool   `json:"playback_paused_default"`
	PlaybackPaused        bool   `json:"playback_paused"`
}

// PlaybackSample counts writes from the current confirmed sessions that
// have sent at least one picture. Target.Flow still holds registration totals.
type PlaybackSample struct {
	VideoFrames uint64
	Bytes       uint64
	Producing   int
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
	RateSampled      bool    `json:"rate_sampled,omitempty"`
}

type Alert struct {
	Source string `json:"source"`
	Target string `json:"target,omitempty"`
	Device string `json:"device,omitempty"`
	Reason string `json:"reason"`
}
