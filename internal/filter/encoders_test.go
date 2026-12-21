//go:build !lite && !liteweb && !windows

package filter

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestEncoderCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ffmpeg")
	script := "#!/bin/sh\n" +
		"test \"$#\" = 2 && test \"$1\" = -hide_banner && test \"$2\" = -encoders || exit 1\n" +
		"printf . >> \"$0.calls\"\n" +
		"cat \"$0.list\"\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", path)
	list := func(entries string) {
		t.Helper()
		if err := os.WriteFile(path+".list", []byte(entries), 0600); err != nil {
			t.Fatal(err)
		}
	}
	checks := func(n int) {
		t.Helper()
		calls, err := os.ReadFile(path + ".calls")
		if err != nil || len(calls) != n {
			t.Fatalf("expected %d capability checks, saw %d (%v)", n, len(calls), err)
		}
	}
	list(" V..... = Video\n V..... libx264 AVC\n V..... libx264rgb h264_nvenc\n A..... h264_nvenc ignored\n")
	spec := config.Filter{ID: "live"}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := Check(spec); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	spec.Encoder = "h264_nvenc"
	if err := Check(spec); err == nil || !strings.Contains(err.Error(), "h264_nvenc") || !strings.Contains(err.Error(), spec.ID) {
		t.Fatalf("missing encoder diagnosis: %v", err)
	}
	checks(1)
	list(" V....D h264_nvenc hardware\r\n")
	if err := Check(spec); err == nil {
		t.Fatal("cache missed unchanged binary")
	}
	checks(1)
	updated := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, updated, updated); err != nil {
		t.Fatal(err)
	}
	if err := Check(spec); err != nil {
		t.Fatal(err)
	}
	spec.PlaceholderSeconds = 3
	if err := Check(spec); err == nil || !strings.Contains(err.Error(), "libx264") {
		t.Fatalf("missing standby encoder diagnosis: %v", err)
	}
	checks(2)
	// A different path to the same executable still has its own inventory.
	another := filepath.Join(dir, "another")
	if err := os.Link(path, another); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", another)
	path = another
	list(" V..... libx264 software\n V....D h264_nvenc hardware\n")
	if err := Check(spec); err != nil {
		t.Fatal(err)
	}
	checks(1)
}
