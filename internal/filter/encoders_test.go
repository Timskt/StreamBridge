//go:build !lite && !liteweb && !windows

package filter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

var hardwareEncoders = []string{"h264_nvenc", "h264_vaapi", "h264_v4l2m2m", "h264_videotoolbox", "h264_qsv", "h264_rkmpp"}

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
	t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", "")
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
	for _, encoder := range hardwareEncoders {
		spec.Encoder = encoder
		if err := Check(spec); err == nil || !strings.Contains(err.Error(), encoder) || !strings.Contains(err.Error(), spec.ID) {
			t.Fatalf("missing encoder diagnosis: %v", err)
		}
	}
	checks(1)
	spec.Encoder = "h264_nvenc"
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
	list(" V..... libx264 software\n V....D h264_nvenc hardware\n V....D h264_vaapi\n V..... h264_v4l2m2m\n V..... h264_videotoolbox\n V..... h264_qsv\n V..... h264_rkmpp\n")
	for _, encoder := range hardwareEncoders {
		spec.Encoder = encoder
		if err := Check(spec); err != nil {
			t.Fatal(err)
		}
	}
	spec.Encoder = "h264_vaapi"
	t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", "private.invalid:0")
	if err := Check(spec); err == nil || strings.Contains(err.Error(), "private.invalid") || !strings.Contains(err.Error(), "STREAMBRIDGE_VAAPI_DEVICE") {
		t.Fatalf("invalid VAAPI device diagnosis: %v", err)
	}
	checks(1)
}

func TestStandbyGenerationReleasesInputButKeepsSlot(t *testing.T) {
	// Keep the first offline encode in progress until cancellation. The
	// stopped decoder cannot drain its queue, even if the camera recovers.
	path := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\n: > \"$0.entered\"\nexec sleep 10\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input, output := media.NewFanout(1), media.NewFanout(1)
	viewer := output.Subscribe(ctx)
	defer viewer.Stop()
	limit := NewLimiter(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunLimited(ctx, config.Filter{ID: "private", PlaceholderSeconds: 1}, input, output, limit)
	}()
	waitActive(t, input, true)
	for deadline := time.Now().Add(4 * time.Second); ; {
		if _, err := os.Stat(path + ".entered"); err == nil {
			break
		} else if !os.IsNotExist(err) || time.Now().After(deadline) {
			t.Fatalf("standby child did not signal startup: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if input.Active() {
		t.Error("standby encoder retained the stopped decoder's camera queue")
	}
	ready, release := limit.reserve()
	defer release()
	if ready == nil {
		t.Fatal("another encoder was admitted while generating standby")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("standby child survived cancellation")
	}
	select {
	case <-ready:
	default:
		t.Fatal("standby encoder retained the slot after shutdown")
	}
}

func TestHardwareFailureProtectsPrivacy(t *testing.T) {
	// The fake child fails after receiving input. Keep both consumers active
	// to cover the shared AU and PS paths, including a full worker retry.
	frame := sample(t, media.CodecH264, "96x64", 2, 0, 10)[0]
	t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", "")
	for _, encoder := range hardwareEncoders {
		t.Run(encoder, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ffmpeg")
			script := "#!/bin/sh\n" +
				"printf '%s\\n' \"$*\" >> \"$0.calls\"\n" +
				"dd bs=1 count=1 >/dev/null 2>/dev/null\n" +
				"echo 'Could not find a valid device: private.invalid' >&2\nexit 1\n"
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STREAMBRIDGE_FFMPEG", path)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			spec := config.Filter{ID: "private", Encoder: encoder, Layers: []config.FilterLayer{{Type: "mask", Width: 96, Height: 64}}}
			in, out := media.NewFanout(4), media.NewFanout(4)
			au, _ := out.SubscribeUnits(ctx)
			ps := out.Subscribe(ctx)
			done := make(chan struct{})
			go func() { defer close(done); Run(ctx, spec, in, out) }()
			attempts := 1
			if encoder == "h264_vaapi" {
				attempts++
			}
			for range attempts {
				waitActive(t, in, true)
				in.PublishUnit(frame)
				waitActive(t, in, false)
				if _, published := out.LastPTS(); published || len(au.C) != 0 || len(ps.C) != 0 {
					t.Fatal("unprocessed picture escaped after encoder failure")
				}
			}
			cancel()
			<-done
			calls, err := os.ReadFile(path + ".calls")
			if err != nil || strings.Count(string(calls), "-c:v "+encoder+" ") != attempts || strings.Contains(string(calls), "libx264") {
				t.Fatalf("unexpected encoder invocations %q (%v)", calls, err)
			}
		})
	}
}
