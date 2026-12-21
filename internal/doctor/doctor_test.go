package doctor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
