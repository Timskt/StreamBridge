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
	Edition   string `json:"edition"`
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	GoVersion string `json:"go_version"`
	CPU       int    `json:"cpu_count"`
}

type ConfigReport struct {
	Readable            bool  `json:"readable"`
	Valid               bool  `json:"valid"`
	Sources             int   `json:"sources"`
	Composites          int   `json:"composites"`
	BackupSources       int   `json:"backup_sources"`
	OnDemandSources     int   `json:"on_demand_sources"`
	GBTargets           int   `json:"gb_targets"`
	ScheduledTargets    int   `json:"scheduled_targets"`
	TargetsWithMediaIPs int   `json:"targets_with_media_ips"`
	RTSPOutputs         int   `json:"rtsp_outputs"`
	RTSPPublishers      int   `json:"rtsp_publishers"`
	SRTOutputs          int   `json:"srt_outputs"`
	WHIPOutputs         int   `json:"whip_outputs"`
	RecordingSources    int   `json:"recording_sources"`
	LoopRecordings      int   `json:"loop_recordings"`
	EventRecordings     int   `json:"event_recordings"`
	EventRingMiB        int64 `json:"event_ring_mib"`
	RecordingLimitMiB   int64 `json:"recording_limit_mib"`
	Scenes              int   `json:"scenes"`
	FilterMaxWorkers    int   `json:"filter_max_workers"`
	MemoryLimitMiB      int   `json:"memory_limit_mib"`
	MaxProcs            int   `json:"max_procs"`
	Filters             int   `json:"filters"`
	SIPEnabled          bool  `json:"sip_enabled"`
	RTSPListener        bool  `json:"rtsp_listener_configured"`
	RTPPortMin          int   `json:"rtp_port_min,omitempty"`
	RTPPortMax          int   `json:"rtp_port_max,omitempty"`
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
	Libx264          bool `json:"libx264"`
	H264VAAPI        bool `json:"h264_vaapi"`
	H264VideoToolbox bool `json:"h264_videotoolbox"`
	H264V4L2M2M      bool `json:"h264_v4l2m2m"`
	H264NVENC        bool `json:"h264_nvenc"`
}

func Inspect(path string) Report {
	r := Report{
		Format:  "streambridge/doctor-1",
		Schema:  SchemaReport{Version: config.CurrentSchemaVersion, Current: config.CurrentSchemaVersion, Known: true},
		Runtime: RuntimeReport{Edition: app.Edition, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version(), CPU: runtime.NumCPU()},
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
	c := r.Configuration
	fmt.Fprintf(&out, "配置 可读=%t 有效=%t 源=%d 拼接=%d 备用=%d 按需=%d\n", c.Readable, c.Valid, c.Sources, c.Composites, c.BackupSources, c.OnDemandSources)
	fmt.Fprintf(&out, "GB目标=%d 定时注册=%d 已配置独立媒体地址=%d\n", c.GBTargets, c.ScheduledTargets, c.TargetsWithMediaIPs)
	fmt.Fprintf(&out, "RTSP输出=%d 其中主动发布=%d SRT输出=%d WHIP输出=%d\n", c.RTSPOutputs, c.RTSPPublishers, c.SRTOutputs, c.WHIPOutputs)
	fmt.Fprintf(&out, "滤镜=%d 定时场景=%d filter_max_workers=%d\n", c.Filters, c.Scenes, c.FilterMaxWorkers)
	fmt.Fprintf(&out, "录像源=%d 循环=%d 事件=%d 事件缓存预算=%d MiB 录像磁盘预算=%d MiB\n", c.RecordingSources, c.LoopRecordings, c.EventRecordings, c.EventRingMiB, c.RecordingLimitMiB)
	fmt.Fprintf(&out, "Go 配置 memory_limit_mib=%d max_procs=%d（0 沿用运行时设置）\n", c.MemoryLimitMiB, c.MaxProcs)
	fmt.Fprintf(&out, "网络接口 %d 个，配置目录磁盘检查=%t，可用空间=%d MiB\n", len(r.Interfaces), r.Disk.Checked, r.Disk.AvailableMB)
	f := r.FFmpeg
	fmt.Fprintf(&out, "FFmpeg 检查=%t 可用=%t 编码器列表读取成功=%t\n", f.Checked, f.Available, f.InventoryRead)
	if f.InventoryRead {
		fmt.Fprintf(&out, "编译支持 libx264=%t h264_nvenc=%t h264_vaapi=%t h264_videotoolbox=%t h264_v4l2m2m=%t\n", f.Libx264, f.H264NVENC, f.H264VAAPI, f.H264VideoToolbox, f.H264V4L2M2M)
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
		Readable: true, Sources: len(c.Sources), Filters: len(c.Filters),
		SIPEnabled: c.HasGB(), RTSPListener: c.RTSPListen != "",
		RTPPortMin: c.SIP.RTPPortMin, RTPPortMax: c.SIP.RTPPortMax,
		FilterMaxWorkers: c.FilterMaxWorkers, MemoryLimitMiB: c.MemoryLimitMiB, MaxProcs: c.MaxProcs,
	}
	for _, f := range c.Filters {
		r.Scenes += len(f.Scenes)
	}
	for _, s := range c.Sources {
		r.GBTargets += len(s.Targets)
		r.RTSPOutputs += len(s.RTSPOutputs)
		r.SRTOutputs += len(s.SRTOutputs)
		r.WHIPOutputs += len(s.WHIPOutputs)
		if s.Composite != nil {
			r.Composites++
		}
		if s.BackupURL != "" {
			r.BackupSources++
		}
		if s.OnDemand {
			r.OnDemandSources++
		}
		for _, target := range s.Targets {
			if target.Schedule != nil {
				r.ScheduledTargets++
			}
			if len(target.MediaIPs) > 0 {
				r.TargetsWithMediaIPs++
			}
		}
		for _, output := range s.RTSPOutputs {
			if output.PublishURL != "" {
				r.RTSPPublishers++
			}
		}
		if s.Recording.Enabled() {
			r.RecordingSources++
			r.RecordingLimitMiB += int64(s.Recording.MaxMiB)
		}
		if s.Recording.LoopSegmentSeconds > 0 {
			r.LoopRecordings++
		}
		if s.Recording.PostEventSeconds > 0 {
			r.EventRecordings++
			r.EventRingMiB += int64(s.Recording.RingMaxMiB)
		}
	}
	return r
}

// Keep hints independent of DNS, reachability and real-time platform state.
func hints(c *config.Config, summary ConfigReport, interfaces []InterfaceInfo) []string {
	var out []string
	if summary.TargetsWithMediaIPs < summary.GBTargets {
		out = append(out, "部分 GB 目标只允许向 SIP 服务器地址发流。平台使用独立媒体节点时，请核对 SDP 接收地址和 media_ips。")
	}
	if summary.SIPEnabled && len(interfaces) > 0 {
		sipHost, _, _ := net.SplitHostPort(c.SIP.ListenAddress)
		if missingBindIP(sipHost, interfaces) || missingBindIP(c.SIP.RTPListenIP, interfaces) {
			out = append(out, "SIP 或 RTP 指定的本机监听地址未出现在已启用的接口中，请核对网卡和监听配置。")
		}
	}
	if summary.MemoryLimitMiB > 0 && summary.EventRingMiB >= int64(summary.MemoryLimitMiB) {
		out = append(out, "事件录像缓存总预算已达到 Go 内存软上限，请核对 ring_max_mib 并为媒体队列预留空间。")
	}
	if summary.FilterMaxWorkers == 0 && summary.Filters+summary.Composites > 0 {
		out = append(out, "滤镜与拼接的编码并发未设上限。低配设备可按 CPU 和内存设置 filter_max_workers，FFmpeg 进程另计内存。")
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
