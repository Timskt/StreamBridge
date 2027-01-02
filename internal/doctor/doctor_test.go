package doctor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func inspectYAML(t *testing.T, raw string) Report {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return Inspect(path)
}

func TestInspectRedactsConfigurationAndSummarizesLocalRTSP(t *testing.T) {
	t.Setenv("STREAMBRIDGE_FFMPEG", filepath.Join(t.TempDir(), "missing"))
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	raw := []byte("log_level: info\nrtsp_listen: 127.0.0.1:8554\nsources:\n  - id: cam\n    url: rtsp://private-user:private-pass@camera.invalid/live\n    rtsp_outputs:\n      - path: /live/cam\n        username: viewer\n        password: private-output\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	report := Inspect(path)
	if !report.Configuration.SettingsValid || report.Runtime.WebSupported != (!app.Lite || app.LiteWeb) || report.Runtime.FiltersSupported != !app.Lite {
		t.Fatalf("wrong edition features: %+v", report.Runtime)
	}
	if report.FFmpeg != (FFmpegInfo{Checked: true}) || report.Configuration.Enabled != report.Configuration.MediaCounts {
		t.Fatal("direct RTSP requires no FFmpeg or optional features")
	}
	if len(report.Errors) != 0 || !report.Configuration.Valid || report.Configuration.RTSPOutputs != 1 {
		t.Fatalf("unexpected report %+v", report)
	}
	var out bytes.Buffer
	if err := Write(&out, report, true); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, secret := range []string{"private-user", "private-pass", "private-output", "camera.invalid", "rtsp://"} {
		if strings.Contains(text, secret) {
			t.Fatalf("report leaked %q", secret)
		}
	}
}

func TestVirtualChannelAccountingAndRedaction(t *testing.T) {
	// This test deliberately has no encoder available, including on Windows.
	// A failed preflight must still report the saved configuration correctly.
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_FFMPEG", filepath.Join(dir, "missing"))
	t.Setenv("TEST_DOCTOR_DIR", dir)
	t.Setenv("TEST_DOCTOR_VALUE", "private-fixture")
	r := inspectYAML(t, `memory_limit_mib: 64
sip: {listen_address: "127.0.0.1:5060"}
rtsp_listen: "127.0.0.1:8554"
sources:
  - id: private-camera
    url: rtsp://camera.invalid/live
    recording: {disabled: true, directory: "${TEST_DOCTOR_DIR}", loop_segment_seconds: 10, post_event_seconds: 5, ring_max_mib: 32}
    targets:
      - id: private-base
        server: server.invalid:5060
        server_id: server
        domain: fixture
        device_id: private-main
        channel_id: private-main
        username: private-user
        password: "${TEST_DOCTOR_VALUE}"
        media_ips: [192.0.2.55]
        virtual_channels: [private-detail]
    virtual_channels:
      - id: private-detail
        channel_id: private-crop
        width: 320
        height: 180
        rtsp_outputs:
          - {path: /private-crop, username: private-user, password: "${TEST_DOCTOR_VALUE}"}
          - {publish_url: "rtsp://relay.invalid/feed"}
          - {disabled: true, publish_url: "rtsp://relay.invalid/paused"}
        recording: {directory: "${TEST_DOCTOR_DIR}", post_event_seconds: 5, ring_max_mib: 16, max_mib: 120}
        targets:
          - id: private-child
            server: server.invalid:5060
            server_id: server
            domain: fixture
            device_id: private-first
            channel_id: private-first
            username: private-user
            password: "${TEST_DOCTOR_VALUE}"
            media_ips: [192.0.2.55]
            playback_paused: true
            schedule: {time_zone: UTC, days: [sun], start: "01:00", end: "02:00"}
          - id: private-off
            disabled: true
            server: server.invalid:5060
            server_id: server
            domain: fixture
            device_id: private-second
            channel_id: private-second
            username: private-user
            password: "${TEST_DOCTOR_VALUE}"
      - id: private-paused
        disabled: true
        width: 160
        height: 90
        recording: {directory: "${TEST_DOCTOR_DIR}", loop_segment_seconds: 30, post_event_seconds: 5, max_mib: 300}
        rtsp_outputs: [{path: /private-paused, username: private-user, password: "${TEST_DOCTOR_VALUE}"}]
`)
	c := r.Configuration
	if !c.SettingsValid || !c.SIPEnabled || !c.RTSPListener || !HasFatal(r) || c.Valid {
		t.Fatalf("expected valid settings but unsupported features or missing encoder: %v", r.Errors)
	}
	want := MediaCounts{
		Sources: 1, VirtualChannels: 2, GBTargets: 3, ScheduledTargets: 1, PlaybackPausedTargets: 1, TargetsWithMediaIPs: 2,
		RTSPOutputs: 4, RTSPPublishers: 2, RecordingSources: 2, RecordingLimitMiB: 420, LoopRecordings: 2, EventRecordings: 3, EventRingMiB: 112,
	}
	active := MediaCounts{
		Sources: 1, VirtualChannels: 1, GBTargets: 2, ScheduledTargets: 1, PlaybackPausedTargets: 1, TargetsWithMediaIPs: 2,
		RTSPOutputs: 2, RTSPPublishers: 1, RecordingSources: 1, RecordingLimitMiB: 120, EventRecordings: 1, EventRingMiB: 16,
	}
	if c.MediaCounts != want || c.Enabled != active {
		t.Fatalf("virtual channel declaration or switch totals incorrect: %+v", c)
	}
	for _, hint := range r.Hints {
		if strings.Contains(hint, "media_ips") || strings.Contains(hint, "ring_max_mib") {
			t.Errorf("disabled outputs generated a warning: %s", hint)
		}
	}
	for _, asJSON := range []bool{false, true} {
		var out bytes.Buffer
		if err := Write(&out, r, asJSON); err != nil {
			t.Fatal(err)
		}
		for _, sensitive := range []string{"private-", ".invalid", "rtsp://", "192.0.2.55", "TEST_DOCTOR", dir} {
			if strings.Contains(out.String(), sensitive) {
				t.Fatalf("nested configuration value in report (json=%t)", asJSON)
			}
		}
		if asJSON {
			var decoded Report
			if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded.Configuration != c || !strings.Contains(out.String(), `"gb_targets": 3`) {
				t.Fatalf("inconsistent JSON counts: %v", err)
			}
		} else if !strings.Contains(out.String(), "GB目标=3") || !strings.Contains(out.String(), "GB目标=2") || !strings.Contains(out.String(), "暂停点播=1") {
			t.Error("missing saved, enabled or playback-paused count")
		}
	}
}

func TestOfflineWebRequirements(t *testing.T) {
	t.Setenv("STREAMBRIDGE_FFMPEG", filepath.Join(t.TempDir(), "missing"))
	const camera = `
sources:
  - id: camera
    url: rtsp://camera.invalid/live
    rtsp_outputs: [{publish_url: "rtsp://relay.invalid/live"}]
`
	for _, tc := range []struct {
		name     string
		setting  string
		required bool
	}{
		{"workflow", "workflow_set_file: private-rules.yaml", true},
		{"storage", "variable_persistence: true", true},
		{"namespaces", "variable_namespaces: [user.plant]", true},
		{"empty_namespaces", "variable_namespaces: []", false},
		{"mqtt", "mqtt: {broker: 'mqtt://broker.invalid', client_id: example, workflow_ids: [notify]}", true},
		{"paused", "mqtt: {disabled: true, broker: 'mqtt://broker.invalid', client_id: example, workflow_ids: [notify]}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := inspectYAML(t, tc.setting+camera)
			if !r.Configuration.SettingsValid || r.Configuration.WebRequired != tc.required || HasFatal(r) != (app.Lite && tc.required) {
				t.Fatalf("unexpected web preflight for %s: %v", app.Edition, r.Errors)
			}
			if tc.name == "workflow" && !strings.Contains(strings.Join(r.Hints, " "), "validate") {
				t.Error("workflow declarations need separate graph validation")
			}
		})
	}
}

func TestSuspendedInputsAndCompositeDependencies(t *testing.T) {
	c := summarize(&config.Config{Sources: []config.Source{
		{ID: "mix", Composite: &config.Composite{Sources: []string{"left", "right"}}, Targets: []config.Platform{{}}},
		{ID: "left", Disabled: true, VirtualChannels: []config.VirtualChannel{{Targets: []config.Platform{{}}}}},
		{ID: "right", SRTOutputs: []config.SRTOutput{{Disabled: true}, {}}, WHIPOutputs: []config.WHIPOutput{{Disabled: true}}},
	}})
	if !c.SIPEnabled || c.GBTargets != 2 || c.Composites != 1 || c.SRTOutputs != 2 || c.WHIPOutputs != 1 {
		t.Fatalf("incomplete saved declarations: %+v", c)
	}
	if c.Enabled != (MediaCounts{Sources: 1, SRTOutputs: 1}) {
		t.Fatalf("disabled input, child or composite appears enabled: %+v", c.Enabled)
	}
}

func TestInspectInvalidConfigReturnsFatalReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte("sources: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	report := Inspect(path)
	if !HasFatal(report) || report.Configuration.SettingsValid || len(report.Errors) == 0 {
		t.Fatalf("invalid config was accepted %+v", report)
	}
}

func TestInspectMissingFileIsFatal(t *testing.T) {
	report := Inspect(filepath.Join(t.TempDir(), "missing.yaml"))
	if !HasFatal(report) || report.Configuration.Readable {
		t.Fatalf("missing file was not reported %+v", report)
	}
}

func TestStaticHintsExcludePublicNATAddresses(t *testing.T) {
	cfg := &config.Config{
		SIP:     config.SIPConfig{ListenAddress: "0.0.0.0:5060", AdvertisedIP: "192.0.2.10", RTPListenIP: "192.0.2.20"},
		Sources: []config.Source{{Targets: []config.Platform{{MediaIPs: []string{"192.0.2.30"}}}}},
	}
	devices := []InterfaceInfo{{Up: true, Addrs: []string{"192.0.2.20/24"}}}
	if got := hints(cfg, summarize(cfg), devices); len(got) != 0 {
		t.Fatal("NAT address should not be treated as a missing bind address", got)
	}
	devices[0].Up = false
	if got := hints(cfg, summarize(cfg), devices); len(got) != 1 || !strings.Contains(got[0], "监听") {
		t.Fatal("missing inactive interface hint", got)
	}
}

func TestDoctorErrorsOmitUntrustedValues(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("duplicate device id for platform %q", "private.invalid:5060"),
		fmt.Errorf("source %q composite input %q must reference a direct camera", "cam", "escaped\"private.invalid"),
		fmt.Errorf("required environment variable PRIVATE_ADDRESS is unset"),
		fmt.Errorf("https://private.invalid/?signature=private"),
	} {
		if got := safeError(err); got == "" || strings.Contains(strings.ToLower(got), "private") {
			t.Fatal("diagnostic must retain a reason and hide values")
		}
	}
}
