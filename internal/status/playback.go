package status

import "streambridge/internal/media"

// Playback describes one INVITE. Milestones are offsets in milliseconds
// from the INVITE, including events completed within the first millisecond.
// Never include a SIP Call-ID, tag, SDP, remote address or error text here.
type Playback struct {
	TargetGeneration uint64           `json:"-"`
	MediaEpoch       uint64           `json:"-"`
	MediaRoute       PlaybackRoute    `json:"-"`
	RouteVideoFrames uint64           `json:"-"`
	RouteSlowWrites  uint64           `json:"-"`
	PreviousWrite    bool             `json:"-"`
	VideoTiming      VideoTiming      `json:"video_timing,omitzero"`
	ID               uint64           `json:"id"`
	Source           string           `json:"source,omitempty"`
	Target           string           `json:"target,omitempty"`
	StartedUnixMS    int64            `json:"started_unix_ms"`
	Transport        string           `json:"transport,omitempty"`
	Stage            string           `json:"stage"`
	Reason           string           `json:"reason,omitempty"`
	SIPStatus        int              `json:"sip_status,omitempty"`
	ElapsedMS        int64            `json:"elapsed_ms"`
	SDPMS            *int64           `json:"sdp_ms,omitempty"`
	AnswerMS         *int64           `json:"answer_ms,omitempty"`
	ContactMode      string           `json:"contact_mode,omitempty"`
	ResponseRoute    string           `json:"response_route,omitempty"`
	ResponseRetries  uint64           `json:"response_retries,omitempty"`
	ACKDatagrams     uint64           `json:"ack_datagrams,omitempty"`
	ACKMS            *int64           `json:"ack_ms,omitempty"`
	ConnectedMS      *int64           `json:"connected_ms,omitempty"`
	WaitKeyframeMS   *int64           `json:"wait_keyframe_ms,omitempty"`
	KeyframeMS       *int64           `json:"keyframe_ms,omitempty"`
	FirstVideoMS     *int64           `json:"first_video_ms,omitempty"`
	SecondVideoMS    *int64           `json:"second_video_ms,omitempty"`
	LastVideoMS      *int64           `json:"last_video_ms,omitempty"`
	ClosedMS         *int64           `json:"closed_ms,omitempty"`
	VideoFrames      uint64           `json:"video_frames"`
	VideoPTS90k      uint32           `json:"video_pts_90k"`
	VideoDTS90k      uint32           `json:"video_dts_90k"`
	ReorderedPTS     uint64           `json:"reordered_pts,omitempty"`
	DTSRegressions   uint64           `json:"dts_regressions,omitempty"`
	AudioPackets     uint64           `json:"audio_packets,omitempty"`
	AudioGapMS       int64            `json:"audio_gap_ms"`
	AudioLeadMS      int64            `json:"audio_lead_ms,omitempty"`
	Bytes            uint64           `json:"bytes"`
	VideoGapMS       int64            `json:"video_gap_ms"`
	MaxVideoGapMS    int64            `json:"max_video_gap_ms"`
	QueuedFrames     int              `json:"queued_frames"`
	QueuePeakFrames  int              `json:"queue_peak_frames"`
	Queue            media.QueueStats `json:"queue,omitzero"`
	TCPFailure       *TCPWriteFailure `json:"tcp_failure,omitempty"`
	TCPWriteMS       int64            `json:"tcp_write_ms"`
	MaxTCPWriteMS    int64            `json:"max_tcp_write_ms"`
	TCPSlowWrites    uint64           `json:"tcp_slow_writes"`
	Recoveries       uint64           `json:"recoveries"`
	ExternalDecode   string           `json:"external_decode"`
}

// PlaybackRoute identifies the encoding stage feeding a GB dialog. A zero
// route identifies the source's direct output. Channel is a local config ID.
type PlaybackRoute struct {
	Filter, Channel string
}

// VideoTiming holds only successfully written videos with a receive timestamp.
// Peaks are independent. The longest-gap fields belong to one specific frame.
type VideoTiming struct {
	Samples         uint64 `json:"samples"`
	MaxProcessingMS int64  `json:"max_processing_ms"`
	MaxQueueMS      int64  `json:"max_queue_ms"`
	MaxTotalMS      int64  `json:"max_total_ms"`
	GapAtMS         int64  `json:"gap_at_ms,omitempty"`
	GapProcessingMS int64  `json:"gap_processing_ms"`
	GapQueueMS      int64  `json:"gap_queue_ms"`
	GapWriteMS      int64  `json:"gap_write_ms"`
}

// TCPWriteFailure counts RFC 4571 wire bytes returned by Write for the
// failed frame. They have not necessarily been acknowledged or decoded.
type TCPWriteFailure struct {
	FrameBytes   int        `json:"frame_bytes"`
	WrittenBytes int        `json:"written_bytes"`
	Video        bool       `json:"video"`
	Keyframe     bool       `json:"keyframe"`
	Socket       *TCPSample `json:"socket,omitempty"`
}

// TCPObservation belongs to a single authenticated live query. Keep it out
// of periodic playback snapshots and exported incident history.
type TCPObservation struct {
	PlaybackID    uint64     `json:"playback_id"`
	StartedUnixMS int64      `json:"started_unix_ms"`
	SampledUnixMS int64      `json:"sampled_unix_ms,omitempty"`
	State         string     `json:"state"`
	Socket        *TCPSample `json:"socket,omitempty"`
}

// TCPSample is an immutable socket snapshot taken on demand or at a write error.
// Optional fields distinguish a measured zero from missing OS support.
type TCPSample struct {
	SendMSSBytes          *uint32 `json:"send_mss_bytes,omitempty"`
	CongestionWindowBytes *uint64 `json:"congestion_window_bytes,omitempty"`
	Timeouts              *uint32 `json:"timeouts,omitempty"`
	Backoff               *uint8  `json:"backoff,omitempty"`

	RTTUS              uint32  `json:"rtt_us"`
	SendWindowBytes    *uint32 `json:"send_window_bytes,omitempty"`
	RetransmittedBytes uint64  `json:"retransmitted_bytes"`
	UnackedSegments    *uint32 `json:"unacked_segments,omitempty"`
	BytesInFlight      *uint32 `json:"bytes_in_flight,omitempty"`
	UnsentBytes        *uint32 `json:"unsent_bytes,omitempty"`
}
