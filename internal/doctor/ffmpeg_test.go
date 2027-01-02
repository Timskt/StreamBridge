//go:build !windows

package doctor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/ffmpeginfo"
)

// Print only synthetic encoder rows, never the environment or command line.
// An inherited configuration variable fails the probe in the child itself.
func useInventory(t *testing.T, rows string) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
[ -z "$TEST_DOCTOR_CREDENTIAL" ] && [ -z "$STREAMBRIDGE_FFMPEG" ] || exit 1
printf . >> "$0.calls"
[ "$#" = 2 ] && [ "$1" = -hide_banner ] && [ "$2" = -encoders ] || exit 1
` + rows
	if err := os.WriteFile(probe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	t.Setenv("TEST_DOCTOR_CREDENTIAL", "fixture-credential")
	t.Cleanup(func() {
		if calls, err := os.ReadFile(probe + ".calls"); err != nil || string(calls) != "." {
			t.Error("doctor and feature validation must share a single isolated probe")
		}
	})
}

func TestDoctorEncoderInventoryAndBudgets(t *testing.T) {
	useInventory(t, `
echo ' V..... = Video'
echo ' V..... libx264 AVC'
echo ' V..... libx265 HEVC'
echo ' V..... h264_qsv'
echo ' V..... h264_rkmpp'
echo ' V....D h264_vaapi'
echo ' V..... h264_v4l2m2m'
echo ' V..... h264_videotoolbox'
echo ' V..... libx264rgb h264_nvenc description'
echo ' A..... h264_nvenc audio'
echo ' V....D h264_nvenc stderr' >&2
`)
	dir := t.TempDir()
	t.Setenv("TEST_DOCTOR_DIR", dir)
	raw := `memory_limit_mib: 64
max_procs: 2
sip: {listen_address: "127.0.0.1:5060"}
filters:
  - id: overlay
    scenes:
      - schedule: {time_zone: UTC, days: [sun], start: "01:00", end: "02:00"}
        layers: [{type: clock}]
    director_scenes: [{id: private-scene, audio: camera, layers: [{type: sharpen}]}]
sources:
  - id: view
    composite: {sources: [east, west]}
    targets:
      - id: primary
        server: "server.invalid:5060"
        server_id: server
        domain: fixture
        username: private-user
        password: "${TEST_DOCTOR_CREDENTIAL}"
        device_id: private-device
        channel_id: private-device
        schedule: {time_zone: UTC, days: [sun], start: "01:00", end: "02:00"}
    recording: {directory: "${TEST_DOCTOR_DIR}", post_event_seconds: 5, loop_segment_seconds: 30}
  - id: east
    url: rtsp://camera.invalid/east
    backup_url: rtsp://camera.invalid/backup
    rtsp_outputs: [{publish_url: "rtsp://relay.invalid/live"}]
    srt_outputs: [{url: "srt://relay.invalid:10000?passphrase=${TEST_DOCTOR_CREDENTIAL}"}]
    whip_outputs: [{url: "https://relay.invalid/whip?token=${TEST_DOCTOR_CREDENTIAL}"}]
  - id: west
    url: rtsp://camera.invalid/west
`
	r := inspectYAML(t, raw)
	if !r.Configuration.SettingsValid || HasFatal(r) != app.Lite {
		t.Fatalf("unexpected validity for %s: %v", app.Edition, r.Errors)
	}
	want := FFmpegInfo{
		Checked: true, Available: true, InventoryRead: true, Libx264: true, Libx265: true,
		H264QSV: true, H264RKMPP: true, H264VAAPI: true, H264V4L2M2M: true, H264VideoToolbox: true,
	}
	if r.FFmpeg != want {
		t.Fatalf("unexpected compiled encoders: %+v", r.FFmpeg)
	}
	c := r.Configuration
	if c.Sources != 3 || c.BackupSources != 1 || c.Composites != 1 || c.OnDemandSources != 2 ||
		c.Filters != 1 || c.Scenes != 1 || c.DirectorScenes != 1 || c.GBTargets != 1 || c.ScheduledTargets != 1 ||
		c.RTSPOutputs != 1 || c.RTSPPublishers != 1 || c.SRTOutputs != 1 || c.WHIPOutputs != 1 ||
		c.RecordingSources != 1 || c.LoopRecordings != 1 || c.EventRecordings != 1 || c.RecordingLimitMiB != 1024 ||
		c.EventRingMiB != 64 || c.MemoryLimitMiB != 64 || c.MaxProcs != 2 {
		t.Fatalf("incorrect aggregate summary: %+v", c)
	}
	for _, json := range []bool{false, true} {
		var out bytes.Buffer
		if err := Write(&out, r, json); err != nil {
			t.Fatal(err)
		}
		for _, required := range []string{"media_ips", "ring_max_mib", "filter_max_workers", "libx265", "h264_qsv", "h264_rkmpp", "h264_vaapi", "h264_v4l2m2m", "h264_videotoolbox"} {
			if !strings.Contains(out.String(), required) {
				t.Errorf("missing %s in report (json=%t)", required, json)
			}
		}
		for _, sensitive := range []string{"fixture-credential", ".invalid", "private-", "TEST_DOCTOR", dir} {
			if strings.Contains(out.String(), sensitive) {
				t.Fatalf("sensitive configuration data in report (json=%t)", json)
			}
		}
	}
}

func TestConfiguredEncodersAreCheckedAgainstEditionAndInventory(t *testing.T) {
	for _, encoder := range []string{"libx265", "h264_qsv", "h264_rkmpp"} {
		raw := `filters: [{id: private-filter, encoder: ` + encoder + `, layers: [{type: sharpen}]}]
sources:
  - id: private-camera
    url: rtsp://camera.invalid/live
    rtsp_outputs: [{filter: private-filter, publish_url: "rtsp://relay.invalid/live"}]
`
		if encoder == "libx265" {
			raw = `sources:
  - id: private-program
    virtual_source: {signal: test, video_codec: h265}
    rtsp_outputs: [{publish_url: "rtsp://relay.invalid/live"}]
`
		}
		for _, listed := range []bool{true, false} {
			name := "missing"
			rows := "echo ' V..... libx264'\n"
			if listed {
				name = "listed"
				rows += "echo ' V..... " + encoder + "'\n"
			}
			t.Run(encoder+"/"+name, func(t *testing.T) {
				useInventory(t, rows)
				r := inspectYAML(t, raw)
				if !r.Configuration.SettingsValid || HasFatal(r) != (app.Lite || !listed) || !r.FFmpeg.InventoryRead || r.FFmpeg.RuntimeTested {
					t.Fatalf("unexpected %s preflight: %v", app.Edition, r.Errors)
				}
				if encoder == "libx265" && (r.Configuration.VirtualSources != 1 || r.Configuration.Enabled.VirtualSources != 1) {
					t.Fatal("missing virtual program count")
				}
				detail := strings.Join(r.Errors, " ")
				if strings.Contains(detail, "private-") || (!app.Lite && !listed && !strings.Contains(detail, encoder)) {
					t.Error("missing encoder must be named without exposing configured IDs")
				}
			})
		}
	}
}

func TestEmptyChildEnvironment(t *testing.T) {
	// Use t.Setenv for restoration, then remove each allowed key entirely.
	for _, entry := range ffmpeginfo.ChildEnv() {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TEST_DOCTOR_CREDENTIAL", "fixture-credential")
	if env := ffmpeginfo.ChildEnv(); env == nil || len(env) != 0 {
		t.Fatal("empty allowlist must produce an explicit empty environment")
	}
}
