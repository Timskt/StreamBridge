//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/virtualsource"
)

func virtualPreviewFixture(t *testing.T) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	t.Setenv("STREAMBRIDGE_FFPROBE", probe)
	const sample = "nullsrc=s=80x48:r=10:d=8,geq=lum=48+2*N:cb=128:cr=128"
	command := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", sample,
		"-threads", "1", "-c:v", "libx264", "-bf", "2", "-g", "10", filepath.Join(root, "preview.mp4"))
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate virtual preview: %v (%s)", err, data)
	}
	return ffmpeg
}

func virtualDraftGateway(t *testing.T) (*Gateway, *input, string) {
	t.Helper()
	ffmpeg := virtualPreviewFixture(t)
	program := config.VirtualSource{Clock: "resume", Width: 80, Height: 48, FPS: 10, BitrateKbps: 350,
		Playlist: []config.VirtualItem{{File: "preview.mp4", Filter: "protected",
			RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 60},
			Condition: &config.AppearanceCondition{Key: "business:play", Operator: "eq", Value: "true"}}}}
	if err := program.Validate(); err != nil {
		t.Fatal(err)
	}
	source := config.Source{ID: "local", VirtualSource: &program, QueueSize: 64, MaxSessions: 2,
		History: config.HistoryConfig{Enabled: true, Seconds: 5, MaxMiB: 1, MaxFrames: 60}}
	in, err := prepareInput(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	in.virtual.SetProgramFilters(program.Playlist, map[string]config.Filter{
		"protected": {ID: "protected", Layers: []config.FilterLayer{{Type: "mask", Width: 16, Height: 16}}},
	})
	in.virtual.SetProgramVariables(nil, func(string) ([]byte, time.Time) { return []byte("true"), time.Now().Add(time.Minute) })
	in.start()
	t.Cleanup(func() {
		in.cancel()
		select {
		case <-in.done:
		case <-time.After(3 * time.Second):
			t.Error("virtual preview input did not exit")
		}
	})
	gateway := &Gateway{ctx: in.ctx, cfg: &config.Config{Sources: []config.Source{source}},
		inputs: map[string]*input{source.ID: in}, filterLimiter: filter.NewLimiter(1)}
	return gateway, in, ffmpeg
}

func TestVirtualProgramPersistenceTogglesDuringPlayback(t *testing.T) {
	virtualPreviewFixture(t)
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	cfg := config.Config{LogLevel: "error", Sources: []config.Source{{ID: "program",
		VirtualSource: &config.VirtualSource{File: "preview.mp4", Clock: "resume", Width: 80, Height: 48, FPS: 10, BitrateKbps: 350},
		RTSPOutputs:   []config.RTSPOutput{{Disabled: true, PublishURL: "rtsp://127.0.0.1:1/program"}},
	}}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var g *Gateway
	ready := make(chan *Gateway, 1)
	done := make(chan error, 1)
	go func() {
		normalized := cfg.WithDefaults()
		done <- RunWithOptions(ctx, &normalized, "fixture", Options{ConfigFile: path,
			Serve: func(ctx context.Context, gateway *Gateway) error {
				ready <- gateway
				<-ctx.Done()
				return nil
			},
		})
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("gateway did not shut down")
		}
	}()
	select {
	case g = <-ready:
	case <-ctx.Done():
		t.Fatal("gateway did not start")
	}
	progressPath := config.AppearanceCheckpointPaths(path)[3]
	if _, err := os.Stat(progressPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("persistence disabled created a progress file")
	}
	preview, ok := g.Preview("program")
	if !ok {
		t.Fatal("subscribe to program")
	}
	defer preview.Stop()
	next, stop := iter.Pull(preview.Frames(ctx))
	defer stop()
	var previous uint32
	var received int
	consume := func() {
		t.Helper()
		frame, ok := next()
		if !ok || frame.Codec != media.CodecH264 || received == 0 && !frame.Random || received > 0 && frame.Timestamp90k-previous != 9000 {
			t.Fatalf("preview did not keep its video timeline after PTS %d: next %d", previous, frame.Timestamp90k)
		}
		previous = frame.Timestamp90k
		received++
	}
	consume()
	_, current := g.ProgramStatus("program")
	if current.EncoderStarts != 1 || current.EncoderPID == 0 {
		t.Fatalf("expected one live encoder: %+v", current)
	}
	pid := current.EncoderPID
	for _, enabled := range []bool{true, false, true} {
		cfg.Sources[0].VirtualSource.PersistProgress = enabled
		raw, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Reload(raw); err != nil {
			t.Fatal(err)
		}
		consume()
		_, current = g.ProgramStatus("program")
		if current.EncoderStarts != 1 || current.EncoderPID != pid || current.ProgressRestored {
			t.Fatalf("progress toggle restarted the running channel: %+v", current)
		}
		waitPreviewCondition(t, "persisted progress agrees with toggle", func() bool {
			raw, err := os.ReadFile(progressPath)
			var doc checkpointFile[virtualsource.Progress]
			return err == nil && json.Unmarshal(raw, &doc) == nil && doc.Version == 1 && doc.Entries != nil && (len(doc.Entries) == 1) == enabled
		})
		consume()
	}
	preview.Stop()
	waitPreviewCondition(t, "no retained virtual playback after releasing preview", func() bool {
		state, program := g.ProgramStatus("program")
		return state == "idle" && program.EncoderPID == 0 && program.ProgressCheckpoint == "ready"
	})
}

func checkVirtualDraftPictures(t *testing.T, ctx context.Context, ffmpeg string, sub media.Subscriber, draft bool) {
	t.Helper()
	const count, size = 6, 80 * 48 * 3 / 2
	var buffer bytes.Buffer
	var received int
	var previous uint32
	var last time.Time
	var gap time.Duration
	for frame := range sub.Frames(ctx) {
		if frame.Codec != media.CodecH264 {
			continue
		}
		if received == 0 && !frame.Random || received > 0 && frame.Timestamp90k-previous != 9000 {
			t.Fatalf("invalid preview frame %d at %d after %d", received, frame.Timestamp90k, previous)
		}
		if !last.IsZero() {
			gap = max(gap, time.Since(last))
		}
		last = time.Now()
		previous = frame.Timestamp90k
		buffer.Write(frame.Payload)
		received++
		if received == count {
			break
		}
	}
	if received != count {
		t.Fatalf("received %d of %d preview frames", received, count)
	}
	pixels := decodeGBScenePictures(t, ctx, ffmpeg, buffer.Bytes(), count, size)
	var before byte
	for i := range count {
		frame := pixels[i*size:]
		if frame[8*80+8] > 22 || (frame[8*80+72] < 22) != draft {
			t.Fatalf("mask lost in frame %d, draft=%t left=%d right=%d", i, draft, frame[8*80+8], frame[8*80+72])
		}
		if value := frame[24*80+40]; value <= before {
			t.Fatalf("preview frame %d did not advance: luma %d after %d", i, value, before)
		} else {
			before = value
		}
	}
	t.Logf("draft=%t, decoded %d advancing frames, last luma %d, max gap %s", draft, received, before, gap)
}

func TestVirtualDraftPreviewKeepsFormalClockIdle(t *testing.T) {
	gateway, in, ffmpeg := virtualDraftGateway(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	draft := config.Filter{ID: "draft", Layers: []config.FilterLayer{{Type: "mask", X: 64, Width: 16, Height: 16}}}
	preview, err := gateway.PreviewWithFilter(ctx, "local", draft)
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Stop()
	checkVirtualDraftPictures(t, ctx, ffmpeg, preview, true)
	preview.Stop()
	if live := in.virtual.Snapshot(); live.VideoFrames != 0 || live.State != "idle" || live.HistoryFrames != 0 || live.VirtualProgram.EncoderStarts != 0 || len(live.VirtualProgram.RateLimits) != 0 || in.source.Fanout.Active() {
		t.Fatalf("draft advanced formal channel: state=%s frames=%d history=%d cursor=%d rate=%+v", live.State, live.VideoFrames, live.HistoryFrames, live.VirtualProgram.PositionMS, live.VirtualProgram.RateLimits)
	}
	formal, ok := gateway.Preview("local")
	if !ok {
		t.Fatal("formal preview")
	}
	defer formal.Stop()
	checkVirtualDraftPictures(t, ctx, ffmpeg, formal, false)
	formal.Stop()
	waitPreviewCondition(t, "formal input release", func() bool { return in.virtual.Snapshot().State == "idle" })
	if live := in.virtual.Snapshot(); live.HistoryFrames == 0 || live.VirtualProgram.EncoderStarts != 1 || len(live.VirtualProgram.RateLimits) != 1 || live.VirtualProgram.RateLimits[0].Starts != 1 {
		t.Fatalf("formal channel did not start normally: %+v", live.VirtualProgram)
	}
}
