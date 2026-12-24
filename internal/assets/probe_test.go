//go:build !lite && !liteweb

package assets

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func validProbeDocument() probeDocument {
	media := probeDocument{Streams: []probeStream{{
		Index: 0, CodecType: "video", CodecName: "h264", Width: 1920, Height: 1080,
		AverageRate: "30000/1001", Duration: "2", Bitrate: "1000000",
	}}}
	media.Format.Name = "mov,mp4,m4a,3gp,3g2,mj2"
	media.Format.Duration, media.Format.Bitrate = "2", "1100000"
	return media
}

func TestVideoMetadataRejectsInvalidBudgets(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*probeDocument)
		issue  string
	}{
		{"dimensions", func(m *probeDocument) { m.Streams[0].Width = MaxDimension + 1 }, "video_dimensions"},
		{"duration", func(m *probeDocument) { m.Format.Duration = "601" }, "video_duration"},
		{"missing-duration", func(m *probeDocument) { m.Format.Duration, m.Streams[0].Duration = "N/A", "N/A" }, "video_duration"},
		{"duration-nan", func(m *probeDocument) { m.Format.Duration, m.Streams[0].Duration = "NaN", "NaN" }, "video_duration"},
		{"fps", func(m *probeDocument) { m.Streams[0].AverageRate = "120/1" }, "video_fps"},
		{"fps-infinity", func(m *probeDocument) { m.Streams[0].AverageRate = "1e308/1e-308" }, "video_fps"},
		{"bitrate", func(m *probeDocument) { m.Format.Bitrate = "64000001" }, "video_bitrate"},
		{"estimated-bitrate", func(m *probeDocument) { m.Format.Duration = "0.00000000001" }, "video_bitrate"},
		{"container", func(m *probeDocument) { m.Format.Name = "hls" }, "video_format"},
		{"missing-video", func(m *probeDocument) { m.Streams = nil }, "video_format"},
		{"multiple-video", func(m *probeDocument) { m.Streams = append(m.Streams, m.Streams[0]) }, "video_streams"},
		{"invalid-codec", func(m *probeDocument) { m.Streams[0].CodecName = "/private/secret" }, "video_streams"},
		{"invalid-audio", func(m *probeDocument) {
			m.Streams = append(m.Streams, probeStream{CodecType: "audio", CodecName: "aac", Channels: 99, SampleRate: "48000"})
		}, "audio_metadata"},
	} {
		t.Run(test.name, func(t *testing.T) {
			media := validProbeDocument()
			test.change(&media)
			item := Metadata{File: "clip.mp4", Kind: "video", SizeBytes: 120000}
			if err := applyVideoMetadata(&item, media, "mov"); !errors.Is(err, ErrInvalid) || item.Validated || item.Issue != test.issue {
				t.Fatalf("expected %s, got %#v and %v", test.issue, item, err)
			}
			if _, err := json.Marshal(item); err != nil {
				t.Fatalf("invalid metadata was unsafe to serialize: %v", err)
			}
		})
	}
}

func TestVideoMetadataIncludesAudioWithoutExposingTags(t *testing.T) {
	media := validProbeDocument()
	media.Streams = append(media.Streams, probeStream{Index: 1, CodecType: "audio", CodecName: "pcm_alaw", Channels: 1, SampleRate: "8000"})
	item := Metadata{File: "clip.mp4", Kind: "video", SizeBytes: 120000}
	if err := applyVideoMetadata(&item, media, "mov"); err != nil || !item.Validated || len(item.Audio) != 1 || item.Audio[0].Codec != "pcm_alaw" || item.Audio[0].SampleRate != 8000 || item.FPS < 29.9 || item.FPS > 30.0 {
		t.Fatalf("unexpected metadata %#v, %v", item, err)
	}
}

func probeScript(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("script-based process boundary checks require a Unix shell")
	}
	path := filepath.Join(t.TempDir(), "ffprobe-test")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFPROBE", path)
}

func openProbeFixture(t *testing.T) *Catalog {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "clip.mp4"), []byte("local bytes for a bounded test process"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	return catalog
}

func TestProbeRestrictsEnvironmentArgumentsAndCleansStaging(t *testing.T) {
	media, err := json.Marshal(validProbeDocument())
	if err != nil {
		t.Fatal(err)
	}
	probeScript(t,
		"[ -z \"$STREAMBRIDGE_TEST_SECRET\" ] || exit 21\n"+
			"seen_input=0\nseen_protocol=0\nseen_drefs=0\n"+
			"while [ \"$#\" -gt 0 ]; do\n"+
			" case \"$1\" in\n"+
			"  -i) [ \"$2\" = asset.mp4 ] || exit 22; seen_input=1;;\n"+
			"  -protocol_whitelist) [ \"$2\" = file ] || exit 23; seen_protocol=1;;\n"+
			"  -enable_drefs) [ \"$2\" = 0 ] || exit 24; seen_drefs=1;;\n"+
			" esac\n shift\ndone\n"+
			"[ \"$seen_input$seen_protocol$seen_drefs\" = 111 ] || exit 25\n"+
			"printf '%s' '"+string(media)+"'\n")
	t.Setenv("STREAMBRIDGE_TEST_SECRET", "private-parent-value")
	staging := t.TempDir()
	t.Setenv("TMPDIR", staging)
	catalog := openProbeFixture(t)
	item, err := catalog.Probe(context.Background(), "clip.mp4")
	if err != nil || !item.Validated {
		t.Fatalf("safe probe process returned %#v, %v", item, err)
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "streambridge-asset-probe-") {
			t.Fatalf("staging remained after probe completion: %s", entry.Name())
		}
	}
}

func TestVideoProbeOutputAndDeadlineAreBounded(t *testing.T) {
	t.Run("output", func(t *testing.T) {
		probeScript(t, "printf '%s' '"+strings.Repeat("x", MaxProbeOutputBytes+1)+"'\n")
		item, err := openProbeFixture(t).Probe(context.Background(), "clip.mp4")
		if !errors.Is(err, ErrProbeFailed) || item.Issue != "probe_output_limit" {
			t.Fatalf("unbounded output returned %#v, %v", item, err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		probeScript(t, "exec sleep 20\n")
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := openProbeFixture(t).Probe(ctx, "clip.mp4"); !errors.Is(err, ErrProbeTimeout) {
			t.Fatalf("deadline returned %v", err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("probe kept running after cancellation")
		}
	})
}

func TestVideoProbeConcurrencyAndExplicitDependency(t *testing.T) {
	catalog := openProbeFixture(t)
	t.Setenv("STREAMBRIDGE_FFPROBE", "relative/ffprobe")
	if ProbeAvailable() {
		t.Fatal("relative probe executable was accepted")
	}
	if _, err := catalog.Probe(context.Background(), "clip.mp4"); !errors.Is(err, ErrProbeUnavailable) {
		t.Fatalf("missing dependency returned %v", err)
	}
	probeScript(t, "exit 27\n")
	probeSlots <- struct{}{}
	defer func() { <-probeSlots }()
	if _, err := catalog.Probe(context.Background(), "clip.mp4"); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent probe bypassed its budget: %v", err)
	}
}
