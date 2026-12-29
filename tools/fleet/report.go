package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"streambridge/internal/status"
)

// Project only numeric resource counters. Never forward the raw status or
// strings supplied by the API, even when inspecting older diagnostics.
type resources struct {
	RSSMiB      float64 `json:"rss_mib,omitempty"`
	LiveHeapMiB float64 `json:"live_heap_mib"`
	Goroutines  int     `json:"goroutines"`
	OpenFDs     int     `json:"open_fds,omitempty"`
	Handles     uint32  `json:"handles,omitempty"`
}

type snapshot struct {
	status.Snapshot
	Resources *resources `json:"resources,omitempty"`
}

// Scoped accounts get a separate representation. The report only needs the
// states of authorized streams.
type observerSnapshot struct {
	Running *bool `json:"running"`
	Streams []struct {
		State string `json:"state"`
	} `json:"streams"`
}

type report struct {
	ObservedAt time.Time `json:"observed_at"`
	Total      int       `json:"total"`
	Healthy    int       `json:"healthy"`
	Nodes      []result  `json:"nodes"`
}

type result struct {
	Name       string         `json:"name"`
	Mode       string         `json:"mode"`
	Role       string         `json:"role,omitempty"`
	Scope      string         `json:"scope,omitempty"`
	Healthy    bool           `json:"healthy"`
	AgeSeconds *int64         `json:"age_seconds,omitempty"`
	Issues     []string       `json:"issues,omitempty"`
	Metrics    *metrics       `json:"metrics,omitempty"`
	Streams    *streamMetrics `json:"streams,omitempty"`
}

type streamMetrics struct {
	Total       int `json:"total"`
	Streaming   int `json:"streaming"`
	Idle        int `json:"idle"`
	Disabled    int `json:"disabled"`
	Unavailable int `json:"unavailable"`
}

type metrics struct {
	Uptime         int64      `json:"uptime_seconds"`
	Sources        int        `json:"sources"`
	Streaming      int        `json:"streaming"`
	Idle           int        `json:"idle"`
	DisabledSource int        `json:"disabled_sources,omitempty"`
	Backup         int        `json:"using_backup"`
	Due            int        `json:"registration_due"`
	Registered     int        `json:"registered"`
	Scheduled      int        `json:"outside_schedule"`
	Disabled       int        `json:"disabled_targets,omitempty"`
	Sessions       int        `json:"sessions"`
	PendingACKs    int        `json:"pending_acks"`
	FirstFrameWait int64      `json:"first_frame_wait_seconds"`
	VideoGap       int64      `json:"video_gap_seconds"`
	Lost           uint64     `json:"lost_packets"`
	Overflows      uint64     `json:"overflows"`
	Rejected       uint64     `json:"rejected_invites"`
	Unmatched      uint64     `json:"unmatched_invites"`
	Oversized      uint64     `json:"oversized_invites"`
	ACKTimeouts    uint64     `json:"ack_timeouts"`
	MediaErrors    uint64     `json:"media_errors"`
	Recent         int        `json:"recent_invites"`
	FirstVideo     int        `json:"recent_first_video"`
	SecondVideo    int        `json:"recent_second_video"`
	MaxGapMS       int64      `json:"recent_max_video_gap_ms"`
	Resources      *resources `json:"resources,omitempty"`
}

func (r *result) add(issue string) {
	if !slices.Contains(r.Issues, issue) {
		r.Issues = append(r.Issues, issue)
	}
}

func (r *result) measure(s *snapshot) {
	r.Scope = "gateway"
	r.Healthy = s.Healthy() && len(r.Issues) == 0
	m := &metrics{
		Uptime: s.UptimeSeconds, Sources: len(s.Sources), Resources: s.Resources,
		Unmatched: s.UnmatchedInvites, Oversized: s.OversizedInvites, Recent: len(s.Playbacks),
	}
	r.Metrics = m
	if !s.Running {
		r.add("not_running")
	}
	for _, a := range s.Alerts {
		switch a.Reason {
		case "input_retry", "input_stalled", "keyframe_wait", "queue_overflow", "packet_loss", "registration_retry", "first_frame_wait", "output_stalled":
			r.add(a.Reason)
		default:
			r.add("gateway_alert")
		}
	}
	for _, source := range s.Sources {
		switch source.State {
		case "streaming":
			m.Streaming++
		case "idle":
			m.Idle++
		case "disabled":
			m.DisabledSource++
		case "waiting_keyframe":
			r.add("keyframe_wait")
		case "retrying":
			r.add("input_retry")
		default:
			r.add("input_not_ready")
		}
		if source.UsingBackup {
			m.Backup++
		}
		m.Lost += source.LostPackets
		m.Overflows += source.Overflows
		for _, target := range source.Targets {
			m.Due++
			switch target.State {
			case "disabled":
				m.Disabled++
				m.Due--
			case "scheduled":
				m.Scheduled++
				m.Due--
			case "registered":
				m.Registered++
			case "retrying":
				r.add("registration_retry")
			default:
				r.add("registration_pending")
			}
			m.Sessions += target.Sessions
			m.PendingACKs += target.PendingACKs
			m.FirstFrameWait = max(m.FirstFrameWait, target.FirstFrameWait)
			m.VideoGap = max(m.VideoGap, target.VideoGap)
			m.Rejected += target.Rejected
			m.ACKTimeouts += target.ACKTimeouts
			m.MediaErrors += target.MediaErrors
		}
	}
	for _, play := range s.Playbacks {
		if play.FirstVideoMS != nil {
			m.FirstVideo++
		}
		if play.SecondVideoMS != nil {
			m.SecondVideo++
		}
		m.MaxGapMS = max(m.MaxGapMS, play.MaxVideoGapMS)
	}
}

func (r *result) measureObserver(s observerSnapshot) {
	r.Scope = "authorized_streams"
	counts := &streamMetrics{Total: len(s.Streams)}
	r.Streams = counts
	if !*s.Running {
		r.add("not_running")
	}
	if counts.Total == 0 {
		r.add("no_authorized_streams")
	}
	for _, stream := range s.Streams {
		switch stream.State {
		case "streaming":
			counts.Streaming++
		case "idle":
			counts.Idle++
		case "disabled":
			counts.Disabled++
		default:
			counts.Unavailable++
			r.add("stream_unavailable")
		}
	}
	r.Healthy = len(r.Issues) == 0
}

func (r report) String() string {
	var out strings.Builder
	fmt.Fprintf(&out, "健康节点 %d/%d\n", r.Healthy, r.Total)
	for _, n := range r.Nodes {
		state := "正常"
		if !n.Healthy {
			state = "异常 " + strings.Join(n.Issues, ", ")
		}
		fmt.Fprintf(&out, "%s [%s] %s", n.Name, n.Mode, state)
		if n.AgeSeconds != nil {
			fmt.Fprintf(&out, "  采样时差 %ds", *n.AgeSeconds)
		}
		out.WriteByte('\n')
		if s := n.Streams; s != nil {
			fmt.Fprintf(&out, "  授权画面 %d  拉流 %d  空闲 %d  停用 %d  不可用 %d\n",
				s.Total, s.Streaming, s.Idle, s.Disabled, s.Unavailable)
		}
		m := n.Metrics
		if m == nil {
			continue
		}
		fmt.Fprintf(&out, "  源 %d  拉流 %d  空闲 %d  备源 %d  注册 %d/%d  计划外 %d  会话 %d  待 ACK %d  等首帧 %ds  停帧 %ds\n",
			m.Sources, m.Streaming, m.Idle, m.Backup, m.Registered, m.Due, m.Scheduled, m.Sessions, m.PendingACKs, m.FirstFrameWait, m.VideoGap)
		fmt.Fprintf(&out, "  累计丢包 %d  队列溢出 %d  拒接 %d  未匹配 %d  超长请求 %d  ACK 超时 %d  媒体错误 %d\n",
			m.Lost, m.Overflows, m.Rejected, m.Unmatched, m.Oversized, m.ACKTimeouts, m.MediaErrors)
		if m.Recent > 0 {
			fmt.Fprintf(&out, "  近期点播 %d  写出首帧 %d  写出第二帧 %d  最长帧间隔 %dms\n", m.Recent, m.FirstVideo, m.SecondVideo, m.MaxGapMS)
		}
		if p := m.Resources; p != nil {
			fmt.Fprintf(&out, "  堆 %.1f MiB  goroutine %d", p.LiveHeapMiB, p.Goroutines)
			if p.RSSMiB > 0 {
				fmt.Fprintf(&out, "  RSS %.1f MiB", p.RSSMiB)
			}
			if p.OpenFDs > 0 {
				fmt.Fprintf(&out, "  FD %d", p.OpenFDs)
			}
			if p.Handles > 0 {
				fmt.Fprintf(&out, "  句柄 %d", p.Handles)
			}
			out.WriteByte('\n')
		}
	}
	return out.String()
}
