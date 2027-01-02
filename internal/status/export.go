package status

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"streambridge/internal/media"
)

func (s Snapshot) Healthy() bool {
	if !s.Running || len(s.Alerts) > 0 {
		return false
	}
	for _, src := range s.Sources {
		if src.State != "streaming" && src.State != "idle" && src.State != "disabled" {
			return false
		}
		for _, target := range src.Targets {
			if !target.RegistrationReady() {
				return false
			}
		}
	}
	return true
}

// Score returns a bounded operational score for dashboards. It is derived
// from the already sampled state and alerts, so calculating it performs no
// network or recovery action. A healthy running gateway scores 100.
func (s Snapshot) Score() int {
	if !s.Running {
		return 0
	}
	score := 100
	for _, source := range s.Sources {
		switch source.State {
		case "streaming", "idle", "disabled":
		case "retrying", "waiting_keyframe":
			score -= 20
		default:
			score -= 30
		}
		for _, target := range source.Targets {
			switch target.State {
			case "registered", "scheduled", "disabled":
			case "retrying":
				score -= 15
			default:
				score -= 25
			}
		}
	}
	for _, alert := range s.Alerts {
		penalty := 10
		switch alert.Reason {
		case "input_stalled", "output_stalled":
			penalty = 30
		case "keyframe_wait", "first_frame_wait":
			penalty = 20
		case "input_retry", "registration_retry", "queue_overflow":
			penalty = 15
		case "packet_loss":
			penalty = 5
		}
		score -= penalty
	}
	return max(0, min(100, score))
}

func (s Snapshot) Metrics(w io.Writer) error {
	var out bytes.Buffer
	flag := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	fmt.Fprintf(&out, "streambridge_healthy %d\nstreambridge_health_score %d\nstreambridge_uptime_seconds %d\nstreambridge_alerts %d\n", flag(s.Healthy()), s.Score(), s.UptimeSeconds, len(s.Alerts))
	fmt.Fprintf(&out, "streambridge_unmatched_invites_total %d\nstreambridge_oversized_invites_total %d\n", s.UnmatchedInvites, s.OversizedInvites)
	fmt.Fprintf(&out, "streambridge_received_acks_total %d\n", s.ReceivedACKs)
	sample := func(labels string, name string, value any) {
		fmt.Fprintf(&out, "streambridge_%s{%s} %v\n", name, labels, value)
	}
	flow := func(labels string, f Flow) {
		sample(labels, "video_frames_total", f.VideoFrames)
		sample(labels, "payload_bytes_total", f.Bytes)
		sample(labels, "video_fps", f.FPS)
		sample(labels, "kilobits_per_second", f.Kbps)
		sample(labels, "rate_sampled", flag(f.RateSampled))
		sample(labels, "connected_seconds", f.ConnectedSeconds)
		sample(labels, "pts_90k", f.PTS90k)
	}
	queue := func(labels string, q media.QueueStats) {
		// A dormant, never-used branch need not create any time series.
		if q == (media.QueueStats{}) {
			return
		}
		sample(labels, "branch_queued_frames", q.QueuedFrames)
		sample(labels, "branch_queue_peak_frames", q.PeakFrames)
		sample(labels, "branch_queue_peak_bytes", q.PeakBytes)
		sample(labels, "branch_queue_frame_overflows_total", q.FrameOverflows)
		sample(labels, "branch_queue_byte_overflows_total", q.ByteOverflows)
		sample(labels, "branch_queue_age_overflows_total", q.AgeOverflows)
		sample(labels, "branch_queue_oversized_units_total", q.OversizedUnits)
		sample(labels, "branch_queue_expired_frames_total", q.ExpiredFrames)
		sample(labels, "branch_queue_dropped_frames_total", q.DroppedFrames)
		sample(labels, "branch_queue_dropped_video_total", q.DroppedVideo)
		sample(labels, "branch_queue_recovery_events_total", q.RecoveryEvents)
	}
	for _, s := range s.Sources {
		input := fmt.Sprintf(`source=%q,direction="input"`, s.ID)
		flow(input, s.Flow)
		sample(input, "input_streaming", flag(s.State == "streaming"))
		sample(input, "input_disabled", flag(s.State == "disabled"))
		sample(input, "lost_packets_total", s.LostPackets)
		sample(input, "keyframe_requests_total", s.KeyframeRequests)
		sample(input, "keyframe_full_rounds_total", s.KeyframeFullRounds)
		sample(input, "keyframe_write_errors_total", s.KeyframeWriteErrors)
		sample(input, "keyframe_retries_total", s.KeyframeRetries)
		sample(input, "queue_overflows_total", s.Overflows)
		queue(input+`,branch="ps"`, s.PSQueue)
		queue(input+`,branch="au"`, s.AUQueue)
		sample(input, "oversized_frames_total", s.OversizedFrames)
		sample(input, "rejected_oversized_access_units_total", s.OversizedAccessUnits)
		sample(input, "retries_total", s.Retries)
		sample(input, "last_frame_seconds", s.LastFrameSeconds)
		for i, t := range s.Targets {
			// A DeviceID and target name may be reused on different registrars.
			output := fmt.Sprintf(`source=%q,direction="output",target=%q,device=%q,index="%d"`, s.ID, t.ID, t.DeviceID, i)
			flow(output, t.Flow)
			sample(output, "registered", flag(t.State == "registered"))
			sample(output, "outside_schedule", flag(t.State == "scheduled"))
			sample(output, "target_disabled", flag(t.State == "disabled"))
			if sip := t.Signaling; sip != nil {
				sample(output, "registrations_total", sip.Registrations)
				sample(output, "registration_failures_total", sip.RegistrationFailures)
				sample(output, "keepalives_total", sip.Keepalives)
				sample(output, "keepalive_failures_total", sip.KeepaliveFailures)
				sample(output, "last_keepalive_timestamp_seconds", sip.LastKeepaliveUnix)
				sample(output, "catalog_queries_total", sip.CatalogQueries)
				sample(output, "catalog_responses_total", sip.CatalogResponses)
				sample(output, "catalog_failures_total", sip.CatalogFailures)
			}
			sample(output, "invites_total", t.Invites)
			sample(output, "accepted_invites_total", t.Accepted)
			sample(output, "rejected_invites_total", t.Rejected)
			sample(output, "pending_acks", t.PendingACKs)
			sample(output, "awaiting_first_video", t.AwaitingFirstVideo)
			sample(output, "confirmed_calls_total", t.Confirmed)
			sample(output, "ack_timeouts_total", t.ACKTimeouts)
			sample(output, "media_errors_total", t.MediaErrors)
			sample(output, "expires_in_seconds", t.ExpiresIn)
			sample(output, "sessions", t.Sessions)
			sample(output, "queued_frames", t.QueuedFrames)
			sample(output, "queue_peak_frames", t.QueuePeakFrames)
			sample(output, "tcp_write_seconds", float64(t.TCPWriteMS)/1000)
			sample(output, "max_tcp_write_seconds", float64(t.MaxTCPWriteMS)/1000)
			sample(output, "tcp_slow_writes", t.TCPSlowWrites)
			sample(output, "first_frame_wait_seconds", t.FirstFrameWait)
			sample(output, "first_video_seconds", float64(t.FirstVideoMS)/1000)
			sample(output, "video_gap_seconds", t.VideoGap)
			sample(output, "max_video_gap_seconds", float64(t.MaxVideoGapMS)/1000)
		}
	}
	_, err := out.WriteTo(w)
	return err
}

const diagnosticsFormat = "streambridge/diagnostics-1"

// Use report-local aliases so the same endpoint can be followed across
// samples, incidents and calls. Live status and webhook routing keep IDs.
func (d *Diagnostics) anonymize() {
	alias := func(prefix string) func(string) string {
		seen := make(map[string]string)
		return func(raw string) string {
			if raw == "" {
				return ""
			}
			if name := seen[raw]; name != "" {
				return name
			}
			name := prefix + strconv.Itoa(len(seen)+1)
			seen[raw] = name
			return name
		}
	}
	source, target := alias("source-"), alias("target-")
	device, filter := alias("device-"), alias("filter-")
	channel := alias("channel-")
	redactTargets := func(original []Target) []Target {
		targets := slices.Clone(original)
		for i := range targets {
			t := &targets[i]
			t.ID, t.DeviceID, t.Filter = target(t.ID), device(t.DeviceID), filter(t.Filter)
			t.VirtualChannels = slices.Clone(t.VirtualChannels)
			for j, id := range t.VirtualChannels {
				t.VirtualChannels[j] = channel(id)
			}
		}
		return targets
	}
	for _, series := range [][]Sample{d.Samples, d.Incident} {
		for i := range series {
			sample := &series[i]
			sample.Sources = slices.Clone(sample.Sources)
			for j := range sample.Sources {
				s := &sample.Sources[j]
				s.ID = source(s.ID)
				s.Targets = redactTargets(s.Targets)
				s.VirtualChannels = slices.Clone(s.VirtualChannels)
				for k := range s.VirtualChannels {
					v := &s.VirtualChannels[k]
					v.ID, v.Name, v.ChannelID, v.Filter = channel(v.ID), "", device(v.ChannelID), filter(v.Filter)
					v.Targets = redactTargets(v.Targets)
				}
			}
			sample.Alerts = slices.Clone(sample.Alerts)
			for j := range sample.Alerts {
				a := &sample.Alerts[j]
				a.Source, a.Target, a.Device = source(a.Source), target(a.Target), device(a.Device)
			}
		}
	}
	for i := range d.Playbacks {
		p := &d.Playbacks[i]
		p.Source, p.Target = source(p.Source), target(p.Target)
	}
}

// WriteHistory replaces only an existing StreamBridge diagnostics export.
// A mistyped flag must never replace the configuration or executable.
func (m *Monitor) WriteHistory(path string) error {
	const prefix = `{"format":"` + diagnosticsFormat + `","samples":`
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("diagnostics path must be a regular file")
		}
		old, err := os.Open(path)
		if err != nil {
			return err
		}
		header := make([]byte, len(prefix))
		_, err = io.ReadFull(old, header)
		if errors.Join(err, old.Close()) != nil || string(header) != prefix {
			return errors.New("diagnostics path contains an unrelated file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".streambridge-history-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(m.Diagnostics())
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
