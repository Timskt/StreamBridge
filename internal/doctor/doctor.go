// Package doctor provides a read-only, credential-free local self-check.
package doctor

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
)

type Report struct {
	Format        string          `json:"format"`
	Schema        SchemaReport    `json:"schema"`
	Runtime       RuntimeReport   `json:"runtime"`
	Configuration ConfigReport    `json:"configuration"`
	Interfaces    []InterfaceInfo `json:"interfaces"`
	Disk          DiskInfo        `json:"disk"`
	FFmpeg        FFmpegInfo      `json:"ffmpeg"`
	Hints         []string        `json:"hints,omitempty"`
	Errors        []string        `json:"errors,omitempty"`
}

type SchemaReport struct {
	Version int  `json:"version"`
	Current int  `json:"current"`
	Known   bool `json:"known"`
}

type RuntimeReport struct {
	Edition          string `json:"edition"`
	WebSupported     bool   `json:"web_supported"`
	FiltersSupported bool   `json:"filters_supported"`
	GOOS             string `json:"goos"`
	GOARCH           string `json:"goarch"`
	GoVersion        string `json:"go_version"`
	CPU              int    `json:"cpu_count"`
}

type ConfigReport struct {
	Readable      bool `json:"readable"`
	SettingsValid bool `json:"settings_valid"`
	Valid         bool `json:"valid"`
	WebRequired   bool `json:"web_required"`
	MediaCounts
	Enabled          MediaCounts `json:"enabled"`
	BackupSources    int         `json:"backup_sources"`
	OnDemandSources  int         `json:"on_demand_sources"`
	Scenes           int         `json:"scenes"`
	DirectorScenes   int         `json:"director_scenes"`
	FilterMaxWorkers int         `json:"filter_max_workers"`
	MemoryLimitMiB   int         `json:"memory_limit_mib"`
	MaxProcs         int         `json:"max_procs"`
	Filters          int         `json:"filters"`
	SIPEnabled       bool        `json:"sip_enabled"`
	RTSPListener     bool        `json:"rtsp_listener_configured"`
	RTPPortMin       int         `json:"rtp_port_min,omitempty"`
	RTPPortMax       int         `json:"rtp_port_max,omitempty"`
}

// MediaCounts describes saved declarations or the subset selected by the
// configuration switches. Neither tracks a live registration or media session.
type MediaCounts struct {
	Sources               int   `json:"sources"`
	Composites            int   `json:"composites"`
	VirtualSources        int   `json:"virtual_sources"`
	VirtualChannels       int   `json:"virtual_channels"`
	GBTargets             int   `json:"gb_targets"`
	ScheduledTargets      int   `json:"scheduled_targets"`
	PlaybackPausedTargets int   `json:"playback_paused_targets"`
	TargetsWithMediaIPs   int   `json:"targets_with_media_ips"`
	RTSPOutputs           int   `json:"rtsp_outputs"`
	RTSPPublishers        int   `json:"rtsp_publishers"`
	SRTOutputs            int   `json:"srt_outputs"`
	WHIPOutputs           int   `json:"whip_outputs"`
	RecordingSources      int   `json:"recording_sources"`
	LoopRecordings        int   `json:"loop_recordings"`
	EventRecordings       int   `json:"event_recordings"`
	EventRingMiB          int64 `json:"event_ring_mib"`
	RecordingLimitMiB     int64 `json:"recording_limit_mib"`
}

type InterfaceInfo struct {
	Name  string   `json:"name"`
	Up    bool     `json:"up"`
	MTU   int      `json:"mtu"`
	Addrs []string `json:"addresses,omitempty"`
}

type DiskInfo struct {
	Path        string `json:"path_type"`
	AvailableMB uint64 `json:"available_mb,omitempty"`
	Checked     bool   `json:"checked"`
}

type FFmpegInfo struct {
	Checked          bool `json:"checked"`
	Available        bool `json:"available"`
	InventoryRead    bool `json:"inventory_read"`
	RuntimeTested    bool `json:"runtime_tested"`
	Libx264          bool `json:"libx264"`
	Libx265          bool `json:"libx265"`
	H264QSV          bool `json:"h264_qsv"`
	H264RKMPP        bool `json:"h264_rkmpp"`
	H264VAAPI        bool `json:"h264_vaapi"`
	H264VideoToolbox bool `json:"h264_videotoolbox"`
	H264V4L2M2M      bool `json:"h264_v4l2m2m"`
	H264NVENC        bool `json:"h264_nvenc"`
}

func Inspect(path string) Report {
	r := Report{
		Format: "streambridge/doctor-1",
		Schema: SchemaReport{Version: config.CurrentSchemaVersion, Current: config.CurrentSchemaVersion, Known: true},
		Runtime: RuntimeReport{
			Edition: app.Edition, WebSupported: !app.Lite || app.LiteWeb, FiltersSupported: !app.Lite,
			GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version(), CPU: runtime.NumCPU(),
		},
	}
	r.Interfaces = interfaces()
	r.Disk = disk(path)
	r.FFmpeg = ffmpeg()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
		r.Errors = append(r.Errors, "配置文件不是可读取的普通文件，或超过 2 MiB")
		return r
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		r.Errors = append(r.Errors, "无法读取配置文件")
		return r
	}
	r.Configuration.Readable = true
	r.Schema = schema(raw)
	cfg, err := config.Parse(raw)
	if err != nil {
		r.Errors = append(r.Errors, safeError(err))
		return r
	}
	r.Configuration = summarize(cfg)
	if err = cfg.Validate(); err != nil {
		r.Errors = append(r.Errors, safeError(err))
		return r
	}
	r.Configuration.SettingsValid = true
	r.Hints = hints(cfg, r.Configuration, r.Interfaces)
	if err = app.CheckFeatures(cfg); err != nil {
		r.Errors = append(r.Errors, safeError(err))
		return r
	}
	r.Configuration.Valid = true
	return r
}

func Write(w io.Writer, r Report, asJSON bool) error {
	if asJSON {
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		return e.Encode(r)
	}
	var out strings.Builder
	fmt.Fprintln(&out, "StreamBridge doctor")
	fmt.Fprintf(&out, "运行环境 %s %s/%s %s，CPU %d\n", r.Runtime.Edition, r.Runtime.GOOS, r.Runtime.GOARCH, r.Runtime.GoVersion, r.Runtime.CPU)
	fmt.Fprintf(&out, "当前版本支持 Web=%t 滤镜=%t\n", r.Runtime.WebSupported, r.Runtime.FiltersSupported)
	fmt.Fprintf(&out, "配置 schema=%d 当前版本=%d 已识别=%t\n", r.Schema.Version, r.Schema.Current, r.Schema.Known)
	c := r.Configuration
	fmt.Fprintf(&out, "配置 可读=%t 参数有效=%t 本机静态预检通过=%t 需要 run --web=%t\n", c.Readable, c.SettingsValid, c.Valid, c.WebRequired)
	fmt.Fprintf(&out, "监听配置 SIP=%t RTSP=%t RTP 端口范围=%d–%d\n", c.SIPEnabled, c.RTSPListener, c.RTPPortMin, c.RTPPortMax)
	writeMediaCounts(&out, "已声明", c.MediaCounts)
	writeMediaCounts(&out, "配置启用（离线统计）", c.Enabled)
	fmt.Fprintf(&out, "备用=%d 按需=%d 滤镜=%d 定时场景=%d 导演场景=%d filter_max_workers=%d\n", c.BackupSources, c.OnDemandSources, c.Filters, c.Scenes, c.DirectorScenes, c.FilterMaxWorkers)
	fmt.Fprintf(&out, "Go 配置 memory_limit_mib=%d max_procs=%d（0 沿用运行时设置）\n", c.MemoryLimitMiB, c.MaxProcs)
	fmt.Fprintf(&out, "网络接口 %d 个，配置目录磁盘检查=%t，可用空间=%d MiB\n", len(r.Interfaces), r.Disk.Checked, r.Disk.AvailableMB)
	f := r.FFmpeg
	fmt.Fprintf(&out, "FFmpeg 检查=%t 找到可执行文件=%t 编码器列表读取成功=%t 实机编码测试=%t\n", f.Checked, f.Available, f.InventoryRead, f.RuntimeTested)
	if f.InventoryRead {
		fmt.Fprintf(&out, "编译支持 libx264=%t libx265=%t h264_nvenc=%t h264_qsv=%t h264_vaapi=%t h264_rkmpp=%t h264_videotoolbox=%t h264_v4l2m2m=%t\n", f.Libx264, f.Libx265, f.H264NVENC, f.H264QSV, f.H264VAAPI, f.H264RKMPP, f.H264VideoToolbox, f.H264V4L2M2M)
	}
	for _, hint := range r.Hints {
		fmt.Fprintf(&out, "提示 %s\n", hint)
	}
	for _, e := range r.Errors {
		fmt.Fprintf(&out, "错误 %s\n", e)
	}
	_, err := io.WriteString(w, out.String())
	return err
}

func writeMediaCounts(out *strings.Builder, label string, m MediaCounts) {
	fmt.Fprintf(out, "%s 源=%d 拼接=%d 虚拟节目源=%d 虚拟通道=%d\n", label, m.Sources, m.Composites, m.VirtualSources, m.VirtualChannels)
	fmt.Fprintf(out, "  GB目标=%d 定时注册=%d 暂停点播=%d 已配置独立媒体地址=%d\n", m.GBTargets, m.ScheduledTargets, m.PlaybackPausedTargets, m.TargetsWithMediaIPs)
	fmt.Fprintf(out, "  RTSP输出=%d 其中主动发布=%d SRT输出=%d WHIP输出=%d\n", m.RTSPOutputs, m.RTSPPublishers, m.SRTOutputs, m.WHIPOutputs)
	fmt.Fprintf(out, "  录像源=%d 循环=%d 事件=%d 事件缓存预算=%d MiB 录像磁盘预算=%d MiB\n", m.RecordingSources, m.LoopRecordings, m.EventRecordings, m.EventRingMiB, m.RecordingLimitMiB)
}

func HasFatal(r Report) bool {
	return len(r.Errors) != 0 || !r.Configuration.Readable || !r.Configuration.Valid
}

func schema(raw []byte) SchemaReport {
	var e struct {
		SchemaVersion int `yaml:"schema_version"`
	}
	if yaml.Unmarshal(raw, &e) != nil {
		return SchemaReport{Current: config.CurrentSchemaVersion}
	}
	if e.SchemaVersion == 0 {
		e.SchemaVersion = config.CurrentSchemaVersion
	}
	return SchemaReport{Version: e.SchemaVersion, Current: config.CurrentSchemaVersion, Known: e.SchemaVersion >= 0 && e.SchemaVersion <= config.CurrentSchemaVersion}
}

func summarize(c *config.Config) ConfigReport {
	r := ConfigReport{
		Readable: true, Filters: len(c.Filters),
		WebRequired: c.HasWorkflowDeployment() || c.HasMQTTWorkflows() || len(c.VariableNamespaces) > 0 ||
			(c.VariablePersistence != nil && *c.VariablePersistence),
		SIPEnabled: c.HasGB(), RTSPListener: c.RTSPListen != "",
		RTPPortMin: c.SIP.RTPPortMin, RTPPortMax: c.SIP.RTPPortMax,
		FilterMaxWorkers: c.FilterMaxWorkers, MemoryLimitMiB: c.MemoryLimitMiB, MaxProcs: c.MaxProcs,
	}
	for _, f := range c.Filters {
		r.Scenes += len(f.Scenes)
		r.DirectorScenes += len(f.DirectorScenes)
	}
	// A composite pauses as a whole if any input is switched off. Inputs
	// may be declared after the composite, so collect the switches first.
	disabled := make(map[string]bool)
	for _, s := range c.Sources {
		if s.Disabled {
			disabled[s.ID] = true
		}
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		r.MediaCounts.addSource(s, false)
		if !s.Disabled && (s.Composite == nil || !slices.ContainsFunc(s.Composite.Sources, func(id string) bool { return disabled[id] })) {
			r.Enabled.addSource(s, true)
		}
		if s.BackupURL != "" {
			r.BackupSources++
		}
		if s.OnDemand {
			r.OnDemandSources++
		}
	}
	return r
}

func (m *MediaCounts) addSource(s *config.Source, enabledOnly bool) {
	m.Sources++
	if s.Composite != nil {
		m.Composites++
	}
	if s.VirtualSource != nil {
		m.VirtualSources++
	}
	for _, output := range s.SRTOutputs {
		if !enabledOnly || !output.Disabled {
			m.SRTOutputs++
		}
	}
	for _, output := range s.WHIPOutputs {
		if !enabledOnly || !output.Disabled {
			m.WHIPOutputs++
		}
	}
	m.addOutputs(s.Targets, s.RTSPOutputs, s.Recording, enabledOnly)
	for _, channel := range s.VirtualChannels {
		if enabledOnly && channel.Disabled {
			continue
		}
		m.VirtualChannels++
		m.addOutputs(channel.Targets, channel.RTSPOutputs, channel.Recording, enabledOnly)
	}
}

func (m *MediaCounts) addOutputs(targets []config.Platform, outputs []config.RTSPOutput, rec config.RecordingConfig, enabledOnly bool) {
	// Catalog entries reference existing channels, without a separate REGISTER.
	for _, target := range targets {
		if enabledOnly && target.Disabled {
			continue
		}
		m.GBTargets++
		if target.Schedule != nil {
			m.ScheduledTargets++
		}
		if target.PlaybackPaused {
			m.PlaybackPausedTargets++
		}
		if len(target.MediaIPs) > 0 {
			m.TargetsWithMediaIPs++
		}
	}
	for _, output := range outputs {
		if enabledOnly && output.Disabled {
			continue
		}
		m.RTSPOutputs++
		if output.PublishURL != "" {
			m.RTSPPublishers++
		}
	}
	// The original report includes saved modes even on paused recorders,
	// but only reserves disk space for a recorder with its switch on.
	if rec.Enabled() {
		m.RecordingSources++
		m.RecordingLimitMiB += int64(rec.MaxMiB)
	} else if enabledOnly {
		return
	}
	if rec.LoopSegmentSeconds > 0 {
		m.LoopRecordings++
	}
	if rec.PostEventSeconds > 0 {
		m.EventRecordings++
		m.EventRingMiB += int64(rec.RingMaxMiB)
	}
}

// Keep hints independent of DNS, reachability and real-time platform state.
func hints(c *config.Config, summary ConfigReport, interfaces []InterfaceInfo) []string {
	var out []string
	if summary.Enabled.TargetsWithMediaIPs < summary.Enabled.GBTargets {
		out = append(out, "部分 GB 目标只允许向 SIP 服务器地址发流。平台使用独立媒体节点时，请核对 SDP 接收地址和 media_ips。")
	}
	if summary.SIPEnabled && len(interfaces) > 0 {
		sipHost, _, _ := net.SplitHostPort(c.SIP.ListenAddress)
		if missingBindIP(sipHost, interfaces) || missingBindIP(c.SIP.RTPListenIP, interfaces) {
			out = append(out, "SIP 或 RTP 指定的本机监听地址未出现在已启用的接口中，请核对网卡和监听配置。")
		}
	}
	if summary.MemoryLimitMiB > 0 && summary.Enabled.EventRingMiB >= int64(summary.MemoryLimitMiB) {
		out = append(out, "事件录像缓存总预算已达到 Go 内存软上限，请核对 ring_max_mib 并为媒体队列预留空间。")
	}
	if summary.FilterMaxWorkers == 0 && summary.Filters+summary.Enabled.Composites+summary.Enabled.VirtualChannels > 0 {
		out = append(out, "滤镜、虚拟通道与拼接的编码并发未设上限。低配设备可按 CPU 和内存设置 filter_max_workers，FFmpeg 进程另计内存。")
	}
	if c.HasWorkflowDeployment() {
		out = append(out, "已检测到工作流部署声明。请使用 Standard 的 validate 命令校验工作流定义。")
	}
	return out
}

func missingBindIP(host string, interfaces []InterfaceInfo) bool {
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() {
		return false
	}
	for _, item := range interfaces {
		if !item.Up {
			continue
		}
		for _, address := range item.Addrs {
			local, _, _ := net.ParseCIDR(address)
			if ip.Equal(local) {
				return false
			}
		}
	}
	return true
}

func interfaces() []InterfaceInfo {
	items, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]InterfaceInfo, 0, len(items))
	for _, i := range items {
		v := InterfaceInfo{Name: i.Name, Up: i.Flags&net.FlagUp != 0, MTU: i.MTU}
		if a, e := i.Addrs(); e == nil {
			for _, x := range a {
				v.Addrs = append(v.Addrs, x.String())
			}
		}
		out = append(out, v)
	}
	return out
}

func disk(path string) DiskInfo {
	r := DiskInfo{Path: "config-directory"}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return r
	}
	r.AvailableMB, r.Checked = diskAvailable(filepath.Dir(path))
	return r
}

func ffmpeg() FFmpegInfo {
	info := FFmpegInfo{Checked: true}
	path, err := ffmpeginfo.Executable()
	if err != nil {
		return info
	}
	info.Available = true
	names, err := ffmpeginfo.VideoEncoders(path)
	if err != nil {
		return info
	}
	info.InventoryRead = true
	info.Libx264 = names.Has("libx264")
	info.Libx265 = names.Has("libx265")
	info.H264QSV = names.Has("h264_qsv")
	info.H264RKMPP = names.Has("h264_rkmpp")
	info.H264NVENC = names.Has("h264_nvenc")
	info.H264VAAPI = names.Has("h264_vaapi")
	info.H264VideoToolbox = names.Has("h264_videotoolbox")
	info.H264V4L2M2M = names.Has("h264_v4l2m2m")
	return info
}

// Validators quote identifiers, registrar addresses and unknown camera names
// with %q. Omit those values even if somebody pasted a URL into an ID field.
var quotedValue = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

func safeError(err error) string {
	if err == nil {
		return ""
	}
	detail := quotedValue.ReplaceAllString(err.Error(), "[已隐藏]")
	if strings.HasPrefix(detail, "required environment variable ") {
		return "配置引用的环境变量未设置"
	}
	lower := strings.ToLower(detail)
	for _, fragment := range []string{"://", "\r", "\n", "password", "token", "secret", "authorization", "passphrase"} {
		if strings.Contains(lower, fragment) {
			return "配置检查失败，错误详情已隐藏"
		}
	}
	return detail
}
