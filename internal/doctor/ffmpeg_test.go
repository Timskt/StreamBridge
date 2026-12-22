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
func TestDoctorEncoderInventoryAndBudgets(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "ffmpeg")
	script := `#!/bin/sh
[ "$#" = 2 ] && [ "$1" = -hide_banner ] && [ "$2" = -encoders ] || exit 1
[ -z "$TEST_DOCTOR_CREDENTIAL" ] && [ -z "$STREAMBRIDGE_FFMPEG" ] || exit 1
printf . >> "$0.calls"
echo ' V..... = Video'
echo ' V..... libx264 AVC'
echo ' V....D h264_vaapi'
echo ' V..... h264_v4l2m2m'
echo ' V..... h264_videotoolbox'
echo ' V..... libx264rgb h264_nvenc description'
echo ' A..... h264_nvenc audio'
echo ' V....D h264_nvenc stderr' >&2
`
	if err := os.WriteFile(probe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	t.Setenv("TEST_DOCTOR_CREDENTIAL", "fixture-credential")
	t.Setenv("TEST_DOCTOR_DIR", dir)
	raw := `memory_limit_mib: 64
max_procs: 2
sip: {listen_address: "127.0.0.1:5060"}
filters:
  - id: overlay
    scenes:
      - schedule: {time_zone: UTC, days: [sun], start: "01:00", end: "02:00"}
        layers: [{type: clock}]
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
	path := filepath.Join(dir, "gateway.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	r := Inspect(path)
	if HasFatal(r) != app.Lite {
		t.Fatalf("unexpected validity for %s: %v", app.Edition, r.Errors)
	}
	if calls, err := os.ReadFile(probe + ".calls"); err != nil || string(calls) != "." {
		t.Fatal("doctor and feature validation must share a single isolated probe")
	}
	want := FFmpegInfo{Checked: true, Available: true, InventoryRead: true, Libx264: true, H264VAAPI: true, H264V4L2M2M: true, H264VideoToolbox: true}
	if r.FFmpeg != want {
		t.Fatalf("unexpected compiled encoders: %+v", r.FFmpeg)
	}
	c := r.Configuration
	if c.Sources != 3 || c.BackupSources != 1 || c.Composites != 1 || c.OnDemandSources != 2 ||
		c.Filters != 1 || c.Scenes != 1 || c.GBTargets != 1 || c.ScheduledTargets != 1 ||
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
		for _, required := range []string{"media_ips", "ring_max_mib", "filter_max_workers", "h264_vaapi", "h264_v4l2m2m", "h264_videotoolbox"} {
			if !strings.Contains(out.String(), required) {
				t.Errorf("missing %s in report (json=%t)", required, json)
			}
		}
		for _, sensitive := range []string{"fixture-credential", ".invalid", "private-user", "private-device", "TEST_DOCTOR", dir} {
			if strings.Contains(out.String(), sensitive) {
				t.Fatalf("sensitive configuration data in report (json=%t)", json)
			}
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
