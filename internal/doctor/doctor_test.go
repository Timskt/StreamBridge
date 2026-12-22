package doctor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"streambridge/internal/config"
)

func TestInspectRedactsConfigurationAndSummarizesLocalRTSP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	raw := []byte("log_level: info\nrtsp_listen: 127.0.0.1:8554\nsources:\n  - id: cam\n    url: rtsp://private-user:private-pass@camera.invalid/live\n    rtsp_outputs:\n      - path: /live/cam\n        username: viewer\n        password: private-output\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	report := Inspect(path)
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

func TestInspectInvalidConfigReturnsFatalReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte("sources: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	report := Inspect(path)
	if !HasFatal(report) || len(report.Errors) == 0 {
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
