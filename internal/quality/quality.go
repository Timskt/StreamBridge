// Package quality derives playback advice from a single gateway status sample.
package quality

import (
	"fmt"
	"math"
	"strings"

	"streambridge/internal/filter"
	"streambridge/internal/status"
)

// Code and Severity are stable identifiers. Message is Chinese display text.
// Target and Device are populated only for GB28181 output observations.
type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Target   string `json:"target,omitempty"`
	Device   string `json:"device,omitempty"`
	Filter   string `json:"filter,omitempty"`
}

const (
	Info    = "info"
	Warning = "warning"
)

// Analyze reports current waits separately from observed maxima and lifetime
// counters. It cannot infer a current loss rate or client playback from them.
func Analyze(s status.Source) []Finding {
	var findings []Finding
	add := func(code, severity, message string) {
		findings = append(findings, Finding{Code: code, Severity: severity, Message: message})
	}
	if caveat := browserCaveat(s.Video); caveat != "" {
		add("browser_codec", Info, caveat)
	}
	if validRate(s.FPS) && float64(s.GOP)/s.FPS >= 6 {
		add("long_gop", Info, fmt.Sprintf("最近两次关键帧相隔 %d 帧，按采样帧率估算约 %.1f 秒。中途点播或丢包恢复可能需要等待下一个关键帧。", s.GOP, float64(s.GOP)/s.FPS))
	}
	if s.State == "streaming" && s.LastFrameSeconds >= stallSeconds(s.FPS) {
		add("input_stalled", Warning, fmt.Sprintf("输入已 %d 秒未收到新视频帧，请检查摄像机和 RTSP 链路。", s.LastFrameSeconds))
	} else if s.MaxInputGapMS >= gapMS(s.FPS) {
		add("input_gap", Info, fmt.Sprintf("曾观测到输入视频相邻帧间隔 %d 毫秒，可对照同一时段的丢包和重连记录。", s.MaxInputGapMS))
	}
	if s.LostPackets > 0 {
		add("packet_loss", Info, fmt.Sprintf("输入累计丢失 %d 个 RTP 包，统计覆盖音视频。请在卡顿时观察计数是否增长。", s.LostPackets))
	}
	if s.Overflows > 0 {
		add("queue_overflow", Info, fmt.Sprintf("订阅队列累计溢出 %d 次，受影响的订阅者可能要等待关键帧恢复。", s.Overflows))
	}
	if s.OversizedFrames > 0 {
		add("oversized_frame", Info, fmt.Sprintf("累计有 %d 帧超过队列字节预算。队列可单独接纳超大帧，请核对关键帧大小和带宽余量。", s.OversizedFrames))
	}
	for _, target := range s.Targets {
		if target.Sessions > 0 {
			findings = analyzeTarget(findings, s.FPS, target)
		}
	}
	return findings
}

// AnalyzeProcessing compares the shared encoder's own input and output
// counters. GB registration totals can include different renditions and
// are unsuitable for measuring encoder throughput.
func AnalyzeProcessing(source, template string, branch filter.ProcessingStatus) (Finding, bool) {
	if branch.State != "encoding" || !branch.RateSampled || !validRate(branch.InputFPS) ||
		branch.OutputFPS < 0 || math.IsNaN(branch.OutputFPS) || math.IsInf(branch.OutputFPS, 0) {
		return Finding{}, false
	}
	expected := branch.InputFPS
	if branch.FPSLimit > 0 {
		expected = min(expected, float64(branch.FPSLimit))
	}
	if expected < 5 || branch.OutputFPS >= expected*0.6 {
		return Finding{}, false
	}
	name := template
	if name == "" {
		name = source
	}
	return Finding{Code: "rendition_slow", Severity: Warning, Filter: template,
		Message: fmt.Sprintf("编码分支 %s 本次采样产出 %.1f 帧/秒，预期约 %.1f 帧/秒。若持续偏低，请对照分支进程负载、排队和跳帧计数。", name, branch.OutputFPS, expected)}, true
}

func browserCaveat(v status.Video) string {
	codec := "高位深视频"
	switch strings.ToUpper(v.Codec) {
	case "H265", "H.265", "HEVC":
		codec = "H.265 / HEVC"
		if v.Profile == 2 {
			codec += " Main 10"
		}
	case "H264", "H.264", "AVC":
		codec = "H.264"
		fallthrough
	default:
		if v.Depth <= 8 {
			return ""
		}
	}
	if v.Depth > 0 {
		codec += fmt.Sprintf(" %d 位", v.Depth)
	}
	if v.Width > 0 && v.Height > 0 {
		codec += fmt.Sprintf(" %d×%d", v.Width, v.Height)
	}
	return "输入为 " + codec + "。若平台透传，部分浏览器或设备可能无法流畅解码。请核对平台实际输出、封装和终端硬解能力，必要时使用 H.264 8 位输出。"
}

func validRate(fps float64) bool {
	return fps > 0 && !math.IsInf(fps, 0)
}

// Allow four complete frame periods before flagging a gap. With no rate
// estimate, use the monitor's default five-second stall threshold.
func gapMS(fps float64) int64 {
	if !validRate(fps) {
		return 5000
	}
	return max(2000, int64(math.Ceil(4000/fps)))
}

func stallSeconds(fps float64) int64 {
	return max(5, (gapMS(fps)+999)/1000)
}

func analyzeTarget(findings []Finding, inputFPS float64, t status.Target) []Finding {
	add := func(code, severity, message string) {
		findings = append(findings, Finding{Code: code, Severity: severity, Message: message, Target: t.ID, Device: t.DeviceID})
	}
	// Use a configured cap only when this registration serves the main
	// rendition alone. A low observed write rate cannot excuse a stalled call.
	fps := inputFPS
	if t.FilterFPS > 0 && len(t.VirtualChannels) == 0 && validRate(fps) {
		fps = min(fps, float64(t.FilterFPS))
	}
	stall := stallSeconds(fps)
	if t.FirstFrameWait >= stall {
		add("first_frame_wait", Warning, fmt.Sprintf("GB 会话确认后已等待 %d 秒，仍未写出首个视频帧。请检查关键帧到达和滤镜启动情况。", t.FirstFrameWait))
	}
	switch {
	case t.VideoGap >= stall:
		add("output_stalled", Warning, fmt.Sprintf("GB 会话曾写出视频，最近 %d 秒没有新视频帧写出。请对照输入帧进度和目标积压。", t.VideoGap))
	case t.FirstFrameWait > 0 && t.Sessions == 1:
		// An ACKed session waiting for its first frame has no output rate yet.
	case slowOutput(inputFPS, t):
		add("output_slow", Warning, fmt.Sprintf("当前 GB 视频写出 %.1f 帧/秒，输入 %.1f 帧/秒，队列积压 %d 帧。请观察积压是否持续增长。", t.FPS, inputFPS, t.QueuedFrames))
	case t.MaxVideoGapMS >= gapMS(fps):
		add("output_gap", Info, fmt.Sprintf("当前 GB 会话曾出现 %d 毫秒的视频写出间隔。请对照该时段输入与队列记录。", t.MaxVideoGapMS))
	}
	return findings
}

func slowOutput(inputFPS float64, t status.Target) bool {
	// A single sampled FPS dip is inconclusive without queued data. Skip
	// startup, aggregate sessions, sparse input and intentional rate caps.
	return t.Sessions == 1 && t.Filter == "" && len(t.VirtualChannels) == 0 && t.ConnectedSeconds >= 10 &&
		t.QueuedFrames >= 8 && validRate(inputFPS) && inputFPS >= 5 &&
		t.RateSampled && t.FPS >= 0 && t.FPS <= inputFPS/2
}
