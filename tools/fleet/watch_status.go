package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/status"
)

type watchResources struct {
	CPUPercent      *float64 `json:"cpu_percent,omitempty"`
	RSSMiB          *float64 `json:"rss_mib,omitempty"`
	PeakRSSMiB      *float64 `json:"peak_rss_mib,omitempty"`
	PrivateMiB      *float64 `json:"private_mib,omitempty"`
	PeakPrivateMiB  *float64 `json:"peak_private_mib,omitempty"`
	PrivateRSSMiB   *float64 `json:"private_rss_mib,omitempty"`
	AnonymousRSSMiB *float64 `json:"anonymous_rss_mib,omitempty"`
	LiveHeapMiB     *float64 `json:"live_heap_mib,omitempty"`
	GCLiveMiB       *float64 `json:"gc_live_mib,omitempty"`
	RuntimeSysMiB   *float64 `json:"runtime_sys_mib,omitempty"`
	GoRetainedMiB   *float64 `json:"go_retained_mib,omitempty"`
	HeapReleasedMiB *float64 `json:"heap_released_mib,omitempty"`
	MaxProcs        *uint64  `json:"max_procs,omitempty"`
	Goroutines      *uint64  `json:"goroutines,omitempty"`
	OpenFDs         *uint64  `json:"open_fds,omitempty"`
	OpenSockets     *uint64  `json:"open_sockets,omitempty"`
	Endpoints       *uint64  `json:"network_endpoints,omitempty"`
	Threads         *uint64  `json:"threads,omitempty"`
	Handles         *uint64  `json:"handles,omitempty"`
	GCCycles        *uint64  `json:"gc_cycles,omitempty"`
	GCPauseMS       *float64 `json:"gc_pause_ms_total,omitempty"`
}

type watchWorkers struct {
	Active     int      `json:"active"`
	Viewers    int      `json:"viewers,omitempty"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	RSSMiB     *float64 `json:"rss_mib,omitempty"`
}

type watchBranch struct {
	PID        uint32
	CPUPercent *float64 `json:"cpu_percent"`
	RSSMiB     *float64 `json:"rss_mib"`
}

type watchRuntime struct {
	metrics
	InputFrames       uint64 `json:"input_frames"`
	GBWrittenFrames   uint64 `json:"gb_written_frames"`
	InputRetries      uint64 `json:"input_retries"`
	Alerts            int    `json:"alerts"`
	MaxInputGapMS     int64  `json:"max_input_gap_ms,omitempty"`
	ReceivedACKs      uint64 `json:"received_acks,omitempty"`
	TCPWritePeakMS    int64  `json:"tcp_write_peak_ms,omitempty"`
	GBQueuePeakFrames int    `json:"gb_queue_peak_frames,omitempty"`
}

func projectRuntime(s status.Snapshot) watchRuntime {
	var report result
	report.measure(&snapshot{Snapshot: s})
	row := watchRuntime{metrics: *report.Metrics, ReceivedACKs: s.ReceivedACKs, Alerts: len(s.Alerts)}
	for _, source := range s.Sources {
		row.InputFrames += source.VideoFrames
		row.InputRetries += source.Retries
		row.MaxInputGapMS = max(row.MaxInputGapMS, source.MaxInputGapMS)
		for _, target := range source.Targets {
			row.GBWrittenFrames += target.VideoFrames
			row.TCPWritePeakMS = max(row.TCPWritePeakMS, target.MaxTCPWriteMS)
			row.GBQueuePeakFrames = max(row.GBQueuePeakFrames, target.QueuePeakFrames)
		}
	}
	return row
}

type watchSnapshot struct {
	Running    bool            `json:"running"`
	Gateway    watchRuntime    `json:"gateway"`
	Resources  *watchResources `json:"resources,omitempty"`
	Preview    *watchWorkers   `json:"preview_decoders,omitempty"`
	Processing *watchWorkers   `json:"processing_workers,omitempty"`
}

func decodeWatchSnapshot(data []byte) (*watchSnapshot, string) {
	var raw struct {
		status.Snapshot
		Running    *bool           `json:"running"`
		Resources  *watchResources `json:"resources"`
		Preview    *watchWorkers   `json:"preview_decoders"`
		Processing []watchBranch   `json:"processing"`
	}
	if json.Unmarshal(data, &raw) != nil || raw.Running == nil || raw.Resources == nil || *raw.Running && len(raw.Sources) == 0 {
		return nil, "invalid_status"
	}
	raw.Snapshot.Running = *raw.Running
	return &watchSnapshot{Running: *raw.Running, Gateway: projectRuntime(raw.Snapshot), Resources: raw.Resources, Preview: raw.Preview, Processing: summarizeWorkers(raw.Processing)}, ""
}

func summarizeWorkers(branches []watchBranch) *watchWorkers {
	if branches == nil {
		return nil
	}
	summary := new(watchWorkers)
	var cpu, rss float64
	haveCPU, haveRSS := true, true
	for _, branch := range branches {
		if branch.PID == 0 {
			continue
		}
		summary.Active++
		if branch.CPUPercent == nil {
			haveCPU = false
		} else {
			cpu += *branch.CPUPercent
		}
		if branch.RSSMiB == nil {
			haveRSS = false
		} else {
			rss += *branch.RSSMiB
		}
	}
	if summary.Active > 0 && haveCPU {
		summary.CPUPercent = &cpu
	}
	if summary.Active > 0 && haveRSS {
		summary.RSSMiB = &rss
	}
	return summary
}

type watchIncident struct {
	Recent    []watchHistorySample `json:"recent,omitempty"`
	Incident  []watchHistorySample `json:"incident,omitempty"`
	Playbacks []status.Playback    `json:"playbacks,omitempty"`
}

type watchHistorySample struct {
	At time.Time `json:"at"`
	watchRuntime
}

func decodeWatchIncident(data []byte) (*watchIncident, string) {
	var input status.Diagnostics
	if json.Unmarshal(data, &input) != nil || input.Format != "streambridge/diagnostics-1" || len(input.Samples) > 120 || len(input.Incident) > 61 || len(input.Playbacks) > 64 {
		return nil, "invalid_diagnostics"
	}
	project := func(series []status.Sample) []watchHistorySample {
		out := make([]watchHistorySample, 0, len(series))
		for _, sample := range series {
			out = append(out, watchHistorySample{At: sample.Time.UTC(), watchRuntime: projectRuntime(sample.Snapshot)})
		}
		return out
	}
	for i := range input.Playbacks {
		p := &input.Playbacks[i]
		p.Source, p.Target = diagnosticAlias(p.Source, "source-"), diagnosticAlias(p.Target, "target-")
		p.Transport = fixedDiagnosticValue(p.Transport, "tcp", "udp")
		p.Stage = fixedDiagnosticValue(p.Stage, "invite", "sdp", "waiting_ack", "connecting", "waiting_video",
			"waiting_keyframe", "first_video", "recovering", "streaming", "closed", "rejected")
		p.ContactMode = fixedDiagnosticValue(p.ContactMode, "register", "keepalive", "configured")
		p.ResponseRoute = fixedDiagnosticValue(p.ResponseRoute, "source", "via")
		p.Reason = fixedDiagnosticValue(p.Reason, "oversized", "unmatched", "conflicting_channel", "identity",
			"unknown_dialog", "pending", "sdp", "media_ip", "rtp_unavailable", "ack_timeout", "bye", "cancelled",
			"stopped", "response_failed", "playback_paused", "target_disabled", "reload_media_capacity",
			"reload_channel_removed", "reload_viewer_changed", "tcp_read", "peer_closed", "rtp_write", "tcp_timeout",
			"tcp_dial", "tcp_dial_timeout", "tcp_dial_bind", "tcp_dial_route", "tcp_dial_refused")
		p.ExternalDecode = "unknown"
	}
	return &watchIncident{Recent: project(input.Samples), Incident: project(input.Incident), Playbacks: input.Playbacks}, ""
}

func diagnosticAlias(value, prefix string) string {
	suffix, ok := strings.CutPrefix(value, prefix)
	if !ok {
		return ""
	}
	number, err := strconv.ParseUint(suffix, 10, 16)
	if err != nil || number == 0 {
		return ""
	}
	return prefix + strconv.FormatUint(number, 10)
}

func fixedDiagnosticValue(value string, allowed ...string) string {
	if value == "" {
		return ""
	}
	for _, expected := range allowed {
		if value == expected {
			return value
		}
	}
	return "other"
}
