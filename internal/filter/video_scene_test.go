//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask(t *testing.T) {
	ff := ffmpeg(t)
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	assetDirectory := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", assetDirectory)
	clip := filepath.Join(assetDirectory, "insert.mp4")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, ff, "-loglevel", "error", "-threads", "1", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1",
		"-vf", "hue=h=120", "-frames:v", "10", "-an", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-y", clip)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate local scene clip: %v: %s", err, output)
	}

	units := sample(t, media.CodecH264, "160x96", 40, 0, 20)
	mask := config.FilterLayer{Type: "mask", X: 20, Y: 20, Width: 40, Height: 30}
	settings := config.Filter{ID: "video-scene", Width: 160, Height: 96, FPS: 20, GOP: 20, Layers: []config.FilterLayer{mask}}
	control, err := applyFilterResult(t, settings, units)
	if err != nil {
		t.Fatal(err)
	}
	settings.Layers = []config.FilterLayer{{Type: "video", File: "insert.mp4", FullFrame: true}, mask}
	inserted, err := applyFilterResult(t, settings, units)
	if err != nil {
		t.Fatal(err)
	}
	if len(inserted) != len(control) || len(inserted) < 35 {
		t.Fatalf("video scene changed source cadence: inserted=%d control=%d", len(inserted), len(control))
	}
	for i := 1; i < len(inserted); i++ {
		if inserted[i].PTS90k < inserted[i-1].PTS90k || inserted[i].PTS90k-inserted[i-1].PTS90k > 6000 {
			t.Fatalf("video scene disrupted the camera timeline at frame %d: prior=%d current=%d", i, inserted[i-1].PTS90k, inserted[i].PTS90k)
		}
	}
	controlPixels := decodePictures(t, control, 160, 96)
	insertedPixels := decodePictures(t, inserted, 160, 96)
	frameBytes := 160 * 96 * 3 / 2
	if difference(insertedPixels[:frameBytes], controlPixels[:frameBytes]) < 18 {
		t.Fatal("full-frame video did not replace the camera picture while active")
	}
	if difference(insertedPixels[3*frameBytes:4*frameBytes], insertedPixels[15*frameBytes:16*frameBytes]) < 2 {
		t.Fatal("finite video scene frames did not change")
	}
	if difference(insertedPixels[30*frameBytes:31*frameBytes], controlPixels[30*frameBytes:31*frameBytes]) > 12 {
		t.Fatal("camera picture did not return after the finite video asset reached EOF")
	}
	for _, index := range []int{0, 30} {
		checkPixel(t, insertedPixels[index*frameBytes:], 160, 30, 30, 16)
	}
}

func TestVideoSceneGraphMapsMixedMediaInputsInLayerOrder(t *testing.T) {
	spec := config.Filter{ID: "mixed-media", Layers: []config.FilterLayer{
		{Type: "image", File: "before.png", X: 8, Y: 8, Width: 16, Height: 16},
		{Type: "video", File: "insert.mp4", FullFrame: true},
		{Type: "image", File: "after.png", X: 8, Y: 8, Width: 16, Height: 16},
		{Type: "mask", X: 20, Y: 20, Width: 40, Height: 30},
	}}
	chain, err := graph(spec, videoInfo{codec: media.CodecH264, width: 160, height: 96}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"[1:v]setpts=PTS-STARTPTS", "[2:v]setpts=PTS-STARTPTS", "[3:v]setpts=PTS-STARTPTS"} {
		if !strings.Contains(chain, input) {
			t.Errorf("filtergraph did not map ordered media input %q: %s", input, chain)
		}
	}
	args, err := arguments(spec, videoInfo{codec: media.CodecH264, width: 160, height: 96}, chain)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, asset := range []string{"layer0.png", "layer1.mp4", "layer2.png"} {
		if !strings.Contains(joined, asset) {
			t.Errorf("FFmpeg arguments omitted ordered asset %q: %s", asset, joined)
		}
	}
}

func applyFilterResult(t *testing.T, spec config.Filter, units []media.AccessUnit) ([]media.AccessUnit, error) {
	t.Helper()
	ff := ffmpeg(t)
	info, err := inspect(units[0], videoInfo{})
	if err != nil {
		return nil, err
	}
	staged, err := prepareAssets(spec, false)
	if err != nil {
		return nil, err
	}
	defer staged.close()
	chain, err := graph(spec, info, staged.font)
	if err != nil {
		return nil, err
	}
	args, err := arguments(spec, info, chain)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, ff, args...)
	command.Dir, command.Env = staged.dir, childEnv()
	mux, err := media.NewProgramMuxer(units[0].Codec, "")
	if err != nil {
		return nil, err
	}
	var input bytes.Buffer
	for _, unit := range units {
		unit.PTS90k -= units[0].DTS90k
		unit.DTS90k -= units[0].DTS90k
		packets, err := mux.Mux(unit)
		if err != nil {
			return nil, err
		}
		for _, packet := range packets {
			input.Write(packet.Payload)
		}
	}
	command.Stdin = &input
	var output bytes.Buffer
	command.Stdout = &output
	var diagnostic bytes.Buffer
	command.Stderr = &diagnostic
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("run scene filter: %w: %s", err, diagnostic.String())
	}
	var result []media.AccessUnit
	err = readVideo(bytes.NewReader(output.Bytes()), func(unit media.AccessUnit) error {
		result = append(result, unit)
		return nil
	})
	if err != nil && err != io.EOF {
		return nil, err
	}
	return result, nil
}

func difference(left, right []byte) int {
	if len(left) != len(right) || len(left) == 0 {
		return int(^uint(0) >> 1)
	}
	var total int64
	for i, value := range left {
		delta := int(value) - int(right[i])
		if delta < 0 {
			delta = -delta
		}
		total += int64(delta)
	}
	return int(total / int64(len(left)))
}
