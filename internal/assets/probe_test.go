//go:build !lite && !liteweb

package assets

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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
	media.Streams[0].HasBFrames = 2
	media.Streams = append(media.Streams, probeStream{Index: 1, CodecType: "audio", CodecName: "pcm_alaw", Channels: 1, SampleRate: "8000"})
	item := Metadata{File: "clip.mp4", Kind: "video", SizeBytes: 120000}
	if err := applyVideoMetadata(&item, media, "mov"); err != nil || !item.Validated || len(item.Audio) != 1 || item.Audio[0].Codec != "pcm_alaw" || item.Audio[0].SampleRate != 8000 || item.FPS < 29.9 || item.FPS > 30.0 {
		t.Fatalf("unexpected metadata %#v, %v", item, err)
	}
	if item.HasBFrames != 2 {
		t.Fatalf("lost video reorder depth: %d", item.HasBFrames)
	}
}

func TestVideoMetadataTrackTiming(t *testing.T) {
	for _, test := range []struct {
		name, container, start, duration, tag string
		want                                  float64
	}{
		{"long-audio", "7.5", "5", "N/A", "00:00:06.100000000", 1.1},
		{"short-audio", "6.1", "5", "", "00:00:06.100000000", 1.1},
		{"container-only", "6.1", "5", "", "", 1.1},
		{"zero-start", "62", "0", "", "00:01:01.510000000", 61.51},
		{"explicit-duration", "6.1", "5", "1.1", "00:00:05.800000000", 1.1},
		{"no-duration", "", "5", "", "", 0},
		{"missing-start", "3", "N/A", "", "00:00:02", 2},
		{"invalid-start", "6.1", "NaN", "", "00:00:06.100000000", 0},
		{"invalid-tag", "6.1", "5", "", "not-a-timestamp", 1.1},
		{"tag-past-container", "6.1", "5", "", "00:11:00", 1.1},
		{"tag-before-picture", "6.1", "5", "", "00:00:01.000000000", 1.1},
		{"invalid-container", "601", "5", "", "00:00:06.100000000", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := validProbeDocument()
			doc.Format.Name, doc.Format.Duration = "matroska,webm", test.container
			doc.Streams[0].Start, doc.Streams[0].Duration = test.start, test.duration
			doc.Streams[0].Tags.Duration = test.tag
			doc.Streams = append(doc.Streams, probeStream{Index: 1, CodecType: "audio", CodecName: "aac", Channels: 2, SampleRate: "48000"})
			item := Metadata{File: "clip.mkv", Kind: "video", SizeBytes: 120000}
			err := applyVideoMetadata(&item, doc, "matroska")
			if test.want == 0 {
				if !errors.Is(err, ErrInvalid) || item.Validated {
					t.Fatalf("invalid timing accepted: %+v, %v", item, err)
				}
				return
			}
			if err != nil || !item.Validated || item.VideoDurationSeconds != test.want {
				t.Fatalf("expected %.6fs of pictures, got %+v, %v", test.want, item, err)
			}
		})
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

func TestPlaybackProbeQueueRespectsDeadline(t *testing.T) {
	media, err := json.Marshal(validProbeDocument())
	if err != nil {
		t.Fatal(err)
	}
	probeScript(t, "printf '%s' '"+string(media)+"'\n")
	catalog := openProbeFixture(t)

	// Hold the only slot so playback validation exercises the wait path.
	probeSlots <- struct{}{}
	func() {
		defer func() { <-probeSlots }()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := catalog.ProbeForPlayback(ctx, "clip.mp4"); !errors.Is(err, ErrProbeTimeout) {
			t.Fatalf("waiting for playback probe slot returned %v", err)
		}
		if _, err := catalog.Probe(t.Context(), "clip.mp4"); !errors.Is(err, ErrBusy) {
			t.Fatalf("waiting playback probe released a slot it did not own: %v", err)
		}
	}()
	if item, err := catalog.ProbeForPlayback(t.Context(), "clip.mp4"); err != nil || !item.Validated {
		t.Fatalf("probe after slot release returned %#v, %v", item, err)
	}
}

func TestProgramAssetReusesOnlyTheValidatedVideo(t *testing.T) {
	media := validProbeDocument()
	media.Streams = append(media.Streams, probeStream{Index: 1, CodecType: "audio", CodecName: "aac", SampleRate: "48000", Channels: 2})
	document, err := json.Marshal(media)
	if err != nil {
		t.Fatal(err)
	}
	probeScript(t, "printf '%s' '"+string(document)+"'\n")
	catalog := openProbeFixture(t)
	info, known, err := catalog.ProbeProgramAsset(t.Context(), "clip.mp4")
	if err != nil || !info.Validated || len(info.Audio) != 1 || known == nil {
		t.Fatalf("could not inspect playlist video: %v", err)
	}
	info.Audio[0].Channels = 7
	// An unrelated background job holds the sole probe slot. Unchanged
	// media can still come on air. The generic path has to wait.
	func() {
		probeSlots <- struct{}{}
		defer func() { <-probeSlots }()
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		for range 2 {
			work := t.TempDir()
			name, got, err := catalog.StageProgramAsset(ctx, "clip.mp4", work, known)
			if err != nil || !got.Validated || len(got.Audio) != 1 || got.Audio[0].Channels != 2 {
				t.Fatalf("private validation blocked or aliased metadata: %v", err)
			}
			got.Audio[0].Channels = 8
			if contents, err := os.ReadFile(filepath.Join(work, name)); err != nil || string(contents) != "local bytes for a bounded test process" {
				t.Fatal("wrong private copy")
			}
		}
		if _, _, err := catalog.StageLive(ctx, "clip.mp4", t.TempDir()); !errors.Is(err, ErrProbeTimeout) {
			t.Fatalf("uncached staging ignored probe admission: %v", err)
		}
	}()
	// Same name, length, inode and mtime, different bytes. A catalog stat
	// cache hit must never be sufficient for actual playback.
	file := filepath.Join(catalog.root.Name(), "clip.mp4")
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("other bytes for a bounded test process"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	probeScript(t, "exit 13\n")
	if _, _, err := catalog.StageProgramAsset(t.Context(), "clip.mp4", t.TempDir(), known); !errors.Is(err, ErrProbeFailed) {
		t.Fatalf("changed bytes reused old probe: %v", err)
	}
	probeScript(t, "printf '%s' '"+string(document)+"'\n")
	if _, _, err := catalog.StageProgramAsset(t.Context(), "clip.mp4", t.TempDir(), known); err != nil {
		t.Fatalf("replacement failed fresh validation: %v", err)
	}
}

func BenchmarkProgramAssetStaging(b *testing.B) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil || !ProbeAvailable() {
		b.Skip("needs local ffmpeg and ffprobe")
	}
	directory := b.TempDir()
	video := filepath.Join(directory, "motion.mp4")
	if err := exec.CommandContext(b.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=1280x720:r=25:d=4",
		"-threads", "1", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "8M", "-g", "50", "-bf", "2", video).Run(); err != nil {
		b.Fatal(err)
	}
	catalog, err := Open(directory)
	if err != nil {
		b.Fatal(err)
	}
	defer catalog.Close()
	meta, known, err := catalog.ProbeProgramAsset(b.Context(), "motion.mp4")
	if err != nil {
		b.Fatal(err)
	}
	for _, mode := range []string{"probe", "verified_copy"} {
		b.Run(mode, func(b *testing.B) {
			var prior *ProgramAsset
			if mode == "verified_copy" {
				prior = known
			}
			work := b.TempDir()
			b.ReportAllocs()
			b.SetBytes(meta.SizeBytes)
			for b.Loop() {
				name, info, err := catalog.StageProgramAsset(b.Context(), meta.File, work, prior)
				if err != nil || !info.Validated || info.VideoDurationSeconds != meta.VideoDurationSeconds {
					b.Fatalf("staging failed: %v", err)
				}
				if err := os.Remove(filepath.Join(work, name)); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(meta.SizeBytes), "source-B")
		})
	}
}

func TestPlaybackProbeCancellationCleansActiveProcessAndStaging(t *testing.T) {
	staging := t.TempDir()
	t.Setenv("TMPDIR", staging)
	probeScript(t, "touch started\nexec sleep 20\n")
	catalog := openProbeFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := catalog.ProbeForPlayback(ctx, "clip.mp4")
		result <- err
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	started := time.NewTimer(2 * time.Second)
	defer started.Stop()
	for {
		matches, err := filepath.Glob(filepath.Join(staging, "streambridge-asset-probe-*", "started"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 1 {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("probe exited before starting: %v", err)
		case <-started.C:
			t.Fatal("probe did not start")
		case <-tick.C:
		}
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("active playback probe returned %v after cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("playback probe process remained active after cancellation")
	}
	if matches, err := filepath.Glob(filepath.Join(staging, "streambridge-asset-probe-*")); err != nil || len(matches) != 0 {
		t.Fatalf("active probe staging remained after cancellation: %v, %v", matches, err)
	}
	if len(probeSlots) != 0 {
		t.Fatal("active probe retained its slot after cancellation")
	}
}
