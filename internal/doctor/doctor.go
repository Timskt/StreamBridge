// Package doctor provides a read-only, credential-free local self-check.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"streambridge/internal/app"
	"streambridge/internal/config"
)

type Report struct {
	Format        string          `json:"format"`
	Schema        SchemaReport    `json:"schema"`
	Runtime       RuntimeReport   `json:"runtime"`
	Configuration ConfigReport    `json:"configuration"`
	Interfaces    []InterfaceInfo `json:"interfaces"`
	Disk          DiskInfo        `json:"disk"`
	FFmpeg        FFmpegInfo      `json:"ffmpeg"`
	Errors        []string        `json:"errors,omitempty"`
}
type SchemaReport struct {
	Version int  `json:"version"`
	Current int  `json:"current"`
	Known   bool `json:"known"`
}
type RuntimeReport struct {
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	GoVersion string `json:"go_version"`
	CPU       int    `json:"cpu_count"`
}
type ConfigReport struct {
	Readable     bool `json:"readable"`
	Valid        bool `json:"valid"`
	Sources      int  `json:"sources"`
	GBTargets    int  `json:"gb_targets"`
	RTSPOutputs  int  `json:"rtsp_outputs"`
	Filters      int  `json:"filters"`
	SIPEnabled   bool `json:"sip_enabled"`
	RTSPListener bool `json:"rtsp_listener_configured"`
	RTPPortMin   int  `json:"rtp_port_min,omitempty"`
	RTPPortMax   int  `json:"rtp_port_max,omitempty"`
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
	Checked   bool `json:"checked"`
	Available bool `json:"available"`
	Libx264   bool `json:"libx264"`
	H264NVENC bool `json:"h264_nvenc"`
}

func Inspect(path string) Report {
	r := Report{Format: "streambridge/doctor-1", Schema: SchemaReport{Version: config.CurrentSchemaVersion, Current: config.CurrentSchemaVersion, Known: true}, Runtime: RuntimeReport{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version(), CPU: runtime.NumCPU()}, Configuration: ConfigReport{Readable: false}}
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
	fmt.Fprintln(w, "StreamBridge doctor")
	fmt.Fprintf(w, "运行环境 %s/%s %s，CPU %d\n", r.Runtime.GOOS, r.Runtime.GOARCH, r.Runtime.GoVersion, r.Runtime.CPU)
	fmt.Fprintf(w, "配置 可读=%t 有效=%t 源=%d GB目标=%d RTSP输出=%d 滤镜=%d\n", r.Configuration.Readable, r.Configuration.Valid, r.Configuration.Sources, r.Configuration.GBTargets, r.Configuration.RTSPOutputs, r.Configuration.Filters)
	fmt.Fprintf(w, "网络接口 %d 个，磁盘检查=%t，可用空间=%d MiB\n", len(r.Interfaces), r.Disk.Checked, r.Disk.AvailableMB)
	fmt.Fprintf(w, "FFmpeg 检查=%t 可用=%t libx264=%t h264_nvenc=%t\n", r.FFmpeg.Checked, r.FFmpeg.Available, r.FFmpeg.Libx264, r.FFmpeg.H264NVENC)
	for _, e := range r.Errors {
		fmt.Fprintf(w, "错误 %s\n", e)
	}
	return nil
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
	r := ConfigReport{Readable: true, Sources: len(c.Sources), Filters: len(c.Filters), SIPEnabled: c.HasGB(), RTSPListener: c.RTSPListen != "", RTPPortMin: c.SIP.RTPPortMin, RTPPortMax: c.SIP.RTPPortMax}
	for _, s := range c.Sources {
		r.GBTargets += len(s.Targets)
		r.RTSPOutputs += len(s.RTSPOutputs)
	}
	return r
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
	r := FFmpegInfo{Checked: true}
	name := os.Getenv("STREAMBRIDGE_FFMPEG")
	if name == "" {
		name = "ffmpeg"
	} else if !filepath.IsAbs(name) {
		return FFmpegInfo{Checked: true}
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return r
	}
	r.Available = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, p, "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		return r
	}
	s := string(out)
	r.Libx264 = strings.Contains(s, " libx264 ")
	r.H264NVENC = strings.Contains(s, " h264_nvenc ")
	return r
}
func safeError(err error) string {
	if err == nil {
		return ""
	}
	s := strings.ToLower(err.Error())
	for _, w := range []string{"rtsp://", "rtsps://", "password", "token", "secret", "authorization"} {
		if strings.Contains(s, w) {
			return "配置检查失败，错误详情已隐藏"
		}
	}
	return err.Error()
}
