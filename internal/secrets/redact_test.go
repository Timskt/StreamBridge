package secrets

import (
	"errors"
	"strings"
	"testing"
)

func TestRedactRTSPError(t *testing.T) {
	url := "rtsp://admin:password@camera.invalid/live"
	got := RedactRTSPError(errors.New("failed to open "+url), url)
	if strings.Contains(got, "password") || strings.Contains(got, "admin:") {
		t.Fatalf("RTSP credentials leaked: %s", got)
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("expected redaction marker: %s", got)
	}
	usernameOnly := RedactRTSPError(errors.New("failed rtsp://admin@camera.invalid/"), "")
	if strings.Contains(usernameOnly, "admin@") {
		t.Fatalf("RTSP username leaked: %s", usernameOnly)
	}
}
