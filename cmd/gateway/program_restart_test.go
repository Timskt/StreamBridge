//go:build !lite && !liteweb && !windows

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
	"streambridge/internal/virtualsource"
)

func TestVirtualProgramProgressAcrossGatewayProcesses(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required to decode virtual program pictures")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is required to stage the local fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.yaml")
	assetDir := filepath.Join(dir, "assets")
	if err := os.Mkdir(assetDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Deliberately use a different brightness on every source frame. B frames
	// and an off-GOP seek make an accidental return to the opening IDR visible.
	const fixture = "nullsrc=s=80x48:r=10:d=9,geq=lum=42+2*N:cb=128:cr=128"
	clip := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", fixture,
		"-c:v", "libx264", "-threads", "1", "-bf", "2", "-g", "20", filepath.Join(assetDir, "motion.mp4"))
	if output, err := clip.CombinedOutput(); err != nil {
		t.Fatalf("encode local restart fixture: %v (%s)", err, output)
	}
	cfg := config.Config{LogLevel: "error"}
	wallOrigin := time.Now().Add(-3 * time.Second)
	for _, clock := range []string{"resume", "advance", "wall"} {
		spec := config.VirtualSource{File: "motion.mp4", Clock: clock, PersistProgress: clock != "wall",
			Width: 80, Height: 48, FPS: 10, BitrateKbps: 350}
		if clock == "wall" {
			spec.StartAt = wallOrigin.Format(time.RFC3339Nano)
		}
		cfg.Sources = append(cfg.Sources, config.Source{ID: clock,
			VirtualSource: &spec,
			RTSPOutputs:   []config.RTSPOutput{{Disabled: true, PublishURL: "rtsp://127.0.0.1:1/" + clock}},
		})
	}
	writeConfig := func() {
		raw, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig()
	start := func() *liveRestartGateway {
		return startLiveRestartGateway(t, ctx, path, []string{"STREAMBRIDGE_ASSETS=" + assetDir})
	}
	first := start()
	waitProgramRestartIdle(t, ctx, first, "resume", "ready", false)
	resumeInitial := readProgramRestartPictures(t, ctx, first, ffmpeg, "resume")
	advanceInitial := readProgramRestartPictures(t, ctx, first, ffmpeg, "advance")
	wallInitial := readProgramRestartPictures(t, ctx, first, ffmpeg, "wall")
	expectProgramRestartOffset(t, "wall before restart", wallInitial, wallOrigin)
	if resumeInitial.luma != 42 || advanceInitial.luma < 42 || advanceInitial.luma > 44 {
		t.Fatalf("unexpected initial frame brightness: resume=%d advance=%d", resumeInitial.luma, advanceInitial.luma)
	}
	for _, clock := range []string{"resume", "advance"} {
		waitProgramRestartIdle(t, ctx, first, clock, "ready", false)
	}
	first.stop(t)
	saved := readProgramRestartCheckpoint(t, path)
	var resumeNS, advanceNS int64
	for _, point := range saved {
		resumeNS += point.ResumeNS
		advanceNS += point.OriginNS
	}
	if len(saved) != 2 || resumeNS < int64(500*time.Millisecond) || advanceNS == 0 {
		t.Fatalf("normal shutdown lost program progress: %+v", saved)
	}

	// An actual process restart and offline gap distinguish the two clocks.
	time.Sleep(300 * time.Millisecond)
	second := start()
	for _, clock := range []string{"resume", "advance"} {
		waitProgramRestartIdle(t, ctx, second, clock, "ready", true)
	}
	resumed := readProgramRestartPictures(t, ctx, second, ffmpeg, "resume")
	if expected := 42 + 2*int(time.Duration(resumeNS)/(100*time.Millisecond)); resumed.luma != expected {
		t.Fatalf("resume frame brightness %d does not match saved cursor %d ms (expected %d)", resumed.luma, resumeNS/int64(time.Millisecond), expected)
	}
	advanced := readProgramRestartPictures(t, ctx, second, ffmpeg, "advance")
	advance := expectProgramRestartOffset(t, "advance including downtime", advanced, time.Unix(0, advanceNS))
	if advanced.luma == advanceInitial.luma {
		t.Fatal("restored advancing clock restarted from the first frame")
	}
	wall := readProgramRestartPictures(t, ctx, second, ffmpeg, "wall")
	wallFrame := expectProgramRestartOffset(t, "wall after restart", wall, wallOrigin)
	waitProgramRestartIdle(t, ctx, second, "wall", "", false)
	for _, clock := range []string{"resume", "advance"} {
		waitProgramRestartIdle(t, ctx, second, clock, "ready", true)
	}
	second.stop(t)
	t.Logf("real process restart resumed at %d ms, advanced to frame %d over downtime, wall joined frames %d/%d, max received gaps %s/%s/%s",
		resumeNS/int64(time.Millisecond), advance, (wallInitial.luma-42)/2, wallFrame, resumed.maxGap, advanced.maxGap, wall.maxGap)

	for _, source := range cfg.Sources {
		source.VirtualSource.PersistProgress = false
	}
	writeConfig()
	third := start()
	waitProgramRestartIdle(t, ctx, third, "resume", "", false)
	third.stop(t)
	if remaining := readProgramRestartCheckpoint(t, path); len(remaining) != 0 {
		t.Fatalf("disabling persistence failed to clear old program positions: %+v", remaining)
	}
}

func expectProgramRestartOffset(t *testing.T, name string, pictures programRestartPictures, origin time.Time) int64 {
	t.Helper()
	low := pictures.requested.Sub(origin).Milliseconds()/100 - 1
	high := pictures.first.Sub(origin).Milliseconds()/100 + 1
	frame := int64((pictures.luma - 42) / 2)
	for i := low; i <= high; i++ {
		if i%90 == frame {
			return frame
		}
	}
	t.Fatalf("%s first frame %d does not match request-through-delivery window [%d,%d]", name, frame, low, high)
	return 0
}

type programRestartPictures struct {
	luma             int
	requested, first time.Time
	maxGap           time.Duration
}

func readProgramRestartPictures(t *testing.T, ctx context.Context, gateway *liveRestartGateway, ffmpeg, clock string) programRestartPictures {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := programRestartPictures{requested: time.Now()}
	response, err := gateway.get(ctx, "/api/preview?source="+clock)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("%s preview did not open: %s", clock, response.Status)
	}
	const frameCount, frameSize = 6, 80 * 48 * 3 / 2
	var stream bytes.Buffer
	var last time.Time
	var previous uint32
	for i := range frameCount {
		var header [10]byte
		if _, err := io.ReadFull(response.Body, header[:]); err != nil {
			t.Fatalf("read %s preview frame %d header: %v", clock, i, err)
		}
		size, stamp := binary.BigEndian.Uint32(header[:4]), binary.BigEndian.Uint32(header[6:])
		if size == 0 || size > media.MaxAccessUnitSize || header[4] != 1 || i == 0 && header[5] != 1 || i > 0 && stamp-previous != 9000 {
			t.Fatalf("invalid %s preview frame %d: size %d, codec %d, random %d, timestamp %d after %d", clock, i, size, header[4], header[5], stamp, previous)
		}
		if _, err := io.CopyN(&stream, response.Body, int64(size)); err != nil {
			t.Fatalf("read %s preview frame %d: %v", clock, i, err)
		}
		now := time.Now()
		if i == 0 {
			result.first = now
		} else {
			result.maxGap = max(result.maxGap, now.Sub(last))
		}
		last, previous = now, stamp
	}
	response.Body.Close()
	decoder := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-f", "h264", "-i", "pipe:0",
		"-vsync", "0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = &stream
	pixels, err := decoder.Output()
	if err != nil || len(pixels) != frameCount*frameSize || result.maxGap > 350*time.Millisecond {
		t.Fatalf("could not decode paced %s output: %d bytes, gap %s, %v", clock, len(pixels), result.maxGap, err)
	}
	result.luma = int(pixels[24*80+40])
	for i := 1; i < frameCount; i++ {
		if value := int(pixels[i*frameSize+24*80+40]); value != 42+(result.luma-42+2*i)%180 {
			t.Fatalf("%s preview picture %d did not advance from luma %d: %d", clock, i, result.luma, value)
		}
	}
	return result
}

func waitProgramRestartIdle(t *testing.T, ctx context.Context, g *liveRestartGateway, clock, checkpoint string, restored bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	type programState struct {
		State   string
		Program status.VirtualProgram `json:"virtual_program"`
	}
	var state programState
	for ctx.Err() == nil {
		response, err := g.get(ctx, "/api/virtual-program/status?source="+clock)
		if err == nil {
			state = programState{}
			err := json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&state)
			response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK && state.State == "idle" && state.Program.EncoderPID == 0 &&
				state.Program.ProgressCheckpoint == checkpoint && state.Program.ProgressRestored == restored {
				return
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("%s did not return idle with restored=%t: %+v", clock, restored, state)
}

func readProgramRestartCheckpoint(t *testing.T, configPath string) map[string]virtualsource.Progress {
	t.Helper()
	path := config.AppearanceCheckpointPaths(configPath)[3]
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("program checkpoint absent or publicly accessible")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Version int
		Entries map[string]virtualsource.Progress
	}
	if json.Unmarshal(data, &saved) != nil || saved.Version != 1 || saved.Entries == nil || bytes.Contains(data, []byte("motion.mp4")) {
		t.Fatal("invalid or identifying program checkpoint")
	}
	return saved.Entries
}
