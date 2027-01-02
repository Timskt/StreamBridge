//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestFiniteVideoVersionPinKeepsPlayingPixelsAndUsesNextClip(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	for _, asset := range []struct{ file, color string }{{"old.mp4", "red"}, {"new.mp4", "blue"}} {
		cmd := exec.CommandContext(ctx, ff, "-v", "error", "-f", "lavfi", "-i", "color=c="+asset.color+":s=160x96:r=10:d=4", "-an", "-c:v", "libx264", "-preset", "ultrafast", "-threads", "1", "-g", "10", "-bf", "0", "-y", filepath.Join(dir, asset.file))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create %s fixture: %s (%v)", asset.file, bytes.TrimSpace(output), err)
		}
	}
	sample, err := exec.CommandContext(ctx, ff, "-v", "error", "-f", "lavfi", "-i", "color=c=white:s=160x96:r=10", "-frames:v", "1", "-c:v", "libx264", "-threads", "1", "-g", "1", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skip("FFmpeg libx264 fixture generation unavailable")
	}
	var inputAU h264.AnnexB
	if err := inputAU.Unmarshal(sample); err != nil {
		t.Fatal(err)
	}
	rule := &config.AppearanceRule{ID: "insert", Mode: "manual", Playback: "once"}
	mask := config.FilterLayer{Type: "mask", X: 0, Y: 0, Width: 8, Height: 8}
	spec := config.Filter{ID: "main", FPS: 10, GOP: 10, Layers: []config.FilterLayer{
		{Type: "video", File: "old.mp4", FullFrame: true, Appearance: rule}, mask,
	}}
	g, in := detectionGateway(t, spec)
	g.cfg = &config.Config{Filters: []config.Filter{spec}}
	sub, ok := g.Units("cam/main")
	if !ok {
		t.Fatal("filtered output subscription failed")
	}
	defer sub.Stop()
	waitPreviewCondition(t, "source subscription", in.source.Fanout.UnitsActive)
	feedCtx, stopFeed := context.WithCancel(ctx)
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for pts := int64(0); ; pts += 9000 {
			select {
			case <-feedCtx.Done():
				return
			case at := <-ticker.C:
				in.source.Fanout.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: inputAU, Random: true, PTS90k: pts, DTS90k: pts, Received: at})
			}
		}
	}()
	defer func() {
		stopFeed()
		select {
		case <-feedDone:
		case <-time.After(time.Second):
			t.Error("synthetic camera feeder did not stop")
		}
	}()
	command := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "trigger"}
	if _, err := g.Appearance(command); err != nil {
		t.Fatal(err)
	}
	var lastPTS int64 = -1
	decode := func(label, color string) {
		t.Helper()
		deadline := time.NewTimer(7 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case frame, open := <-sub.C:
				if !open {
					t.Fatalf("%s output subscription closed", label)
				}
				if frame.Unit == nil || !frame.Random {
					frame.Release()
					continue
				}
				pts := frame.Unit.PTS90k
				cmd := exec.CommandContext(ctx, ff, "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-frames:v", "1", "-threads", "1", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1")
				cmd.Stdin = bytes.NewReader(frame.Unit.AnnexB())
				frame.Release()
				pixels, err := cmd.Output()
				if err != nil || len(pixels) != 160*96*3 {
					t.Fatalf("decode %s frame: %v, bytes=%d", label, err, len(pixels))
				}
				if pts <= lastPTS {
					t.Fatalf("%s: output PTS did not advance: %d -> %d", label, lastPTS, pts)
				}
				lastPTS = pts
				corner := (3*160 + 3) * 3
				if max(pixels[corner], pixels[corner+1], pixels[corner+2]) > 50 {
					t.Fatalf("%s: privacy mask was lost at PTS %d, RGB=%v", label, pts, pixels[corner:corner+3])
				}
				at := (48*160 + 80) * 3
				r, green, b := int(pixels[at]), int(pixels[at+1]), int(pixels[at+2])
				match := map[string]bool{"red": r > 170 && green < 90 && b < 90, "blue": b > 160 && r < 90 && green < 120, "white": r > 170 && green > 170 && b > 170}[color]
				if match {
					return
				}
			case <-deadline.C:
				t.Fatalf("%s never decoded the expected %s pixels", label, color)
			case <-ctx.Done():
				t.Fatalf("%s stopped before the expected %s pixels", label, color)
			}
		}
	}
	decode("initial activation", "red")

	updated := spec
	updated.Layers = append([]config.FilterLayer(nil), spec.Layers...)
	updated.Layers[0].File = "new.mp4"
	versioned := &config.Config{Filters: []config.Filter{updated}, AssetVersions: []config.AssetFamily{{
		ID:       "asset-00000000000000000000000000000000",
		Current:  config.AssetVersion{File: "new.mp4", SHA256: "0000000000000000000000000000000000000000000000000000000000000000"},
		Previous: []config.AssetVersion{{File: "old.mp4", SHA256: "1111111111111111111111111111111111111111111111111111111111111111"}},
	}}}
	g.mu.Lock()
	if err := in.variants[spec.ID].applyConfiguration(g, in, updated, versioned); err != nil {
		g.mu.Unlock()
		t.Fatal(err)
	}
	g.cfg = versioned
	g.mu.Unlock()
	decode("active version after replacement", "red")
	if !slices.Equal(g.ActiveAssetFiles(), []string{"old.mp4"}) {
		t.Fatal("old version lost its active-file protection before EOF")
	}
	decode("restored camera after natural EOF", "white")
	g.mu.Lock()
	variant := in.variants[spec.ID]
	state := variant.appearance(rule)
	ended := state != nil && !state.active && state.reason == "playback_ended"
	released := variant.pinnedVideoFile() == "" && variant.appearanceWatch == nil && len(g.activeAssetFiles()) == 0
	g.mu.Unlock()
	if !ended || !released {
		t.Fatalf("natural EOF did not retire the playback: ended=%v released=%v", ended, released)
	}
	if _, err := g.Appearance(command); err != nil {
		t.Fatal(err)
	}
	decode("next activation", "blue")
	if !slices.Equal(g.ActiveAssetFiles(), []string{"new.mp4"}) {
		t.Fatal("next activation did not use the new version exclusively")
	}
	sub.Stop()
	waitPreviewCondition(t, "video worker and source subscription retirement", func() bool {
		status := variant.processingStatus()
		return status.State == "idle" && status.PID == 0 && !in.source.Fanout.UnitsActive()
	})
}
