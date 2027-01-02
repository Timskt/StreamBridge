//go:build !lite && !liteweb

package filter

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestCompletedVideoContinuationRequiresSameProtectedOutput(t *testing.T) {
	var p Processing
	mask := config.FilterLayer{Type: "mask", Width: 32, Height: 32}
	clip := config.FilterLayer{Type: "video", File: "clip.mp4", FullFrame: true, PlaybackEpoch: 5}
	base := config.Filter{ID: "view", Layers: []config.FilterLayer{mask}}
	active := config.Filter{ID: "view", Layers: []config.FilterLayer{clip, mask}}
	input, output := media.NewFanout(8), media.NewFanout(8)
	input.SetAudioFormat(media.CodecG711A, 8000, 1)
	output.SetAudioFormat(media.CodecG711A, 8000, 1)
	check := func(label string, a, b config.Filter, want bool) {
		t.Helper()
		if p.CanContinueAfterVideo(a, b, input, output) != want {
			t.Fatalf("%s: want existing process retained=%t", label, want)
		}
	}
	p.reportVideo(videoProgress{epoch: 5, file: "clip.mp4", end: 90000})
	check("cancel", active, base, false)
	p.reportVideo(videoProgress{epoch: 5, file: "clip.mp4", end: 90000, completed: true})
	check("camera", active, base, true)
	changed := base
	changed.Layers = []config.FilterLayer{{Type: "mask", Width: 64, Height: 64}}
	check("different privacy mask", active, changed, false)
	changed = active
	changed.Layers = []config.FilterLayer{clip, mask}
	changed.Layers[0].PlaybackEpoch++
	check("new activation", changed, base, false)
	changed.Layers[0] = clip
	changed.Layers[0].VideoLoop = true
	check("loop", changed, base, false)
	for _, policy := range []string{"asset", "mix"} {
		active.DirectorAudio = policy
		check(policy, active, base, true)
	}
	if !reflect.DeepEqual(active.Layers, []config.FilterLayer{clip, mask}) {
		t.Fatal("completion modified the running render plan")
	}
	input.SetAudioFormat(media.CodecG711U, 8000, 1)
	check("changed law", active, base, false)
	input.SetAudioFormat("", 0, 0)
	check("soundtrack on video-only input", active, base, false)
	input.SetAudioFormat(media.CodecG711A, 8000, 1)
	active.Mute, base.Mute = true, true
	check("temporary soundtrack must disappear", active, base, false)
	active.DirectorAudio = ""
	output.SetAudioFormat("", 0, 0)
	check("muted baseline", active, base, true)
}

// After EOF the live process still owns the original immutable plan. Neither
// a new viewer nor a discontinuity may reopen its deleted one-shot asset.
func TestCompletedVideoIdleAndReopen(t *testing.T) {
	root, temp := t.TempDir(), t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	t.Setenv("TMPDIR", temp)
	file := filepath.Join(root, "clip.mkv")
	makeTimingClip(t, file, true, false)
	units := sample(t, media.CodecH264, "160x96", 42, 0, 25)
	camera := decodePictures(t, units, 160, 96)
	input, output := media.NewFanout(128), media.NewFanout(128)
	input.SetAudioFormat(media.CodecG711U, 8000, 1)
	spec := config.Filter{ID: "resume", Layers: []config.FilterLayer{
		{Type: "video", File: "clip.mkv", FullFrame: true, PlaybackEpoch: 4, Audio: "asset"},
		{Type: "mask", Width: 24, Height: 24},
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var p Processing
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.RunLimitedWithClock(ctx, spec, input, output, nil, nil)
	}()
	defer func() { cancel(); <-done }()
	for round := range 2 {
		reader, ok := output.SubscribeUnits(ctx)
		if !ok {
			t.Fatal("subscription failed")
		}
		waitActive(t, input, true)
		for _, unit := range units {
			unit.PTS90k += int64(round) * 180000
			unit.DTS90k += int64(round) * 180000
			unit.Received = time.Now()
			if err := input.PublishUnit(unit); err != nil {
				t.Fatal(err)
			}
		}
		var video []media.AccessUnit
		for len(video) < 39 {
			if unit := nextUnit(t, reader); unit.IsVideo() {
				video = append(video, unit)
			}
		}
		if _, completed := p.VideoProgress(4); !completed {
			t.Fatal("completion lost across viewer lifecycle")
		}
		if stats := p.Snapshot(); stats.PID == 0 || stats.Starts != uint64(round+1) {
			t.Fatalf("unexpected process activity: %+v", stats)
		}
		if round == 0 {
			if runtime.GOOS == "linux" {
				files, err := filepath.Glob(filepath.Join(temp, "streambridge-filter-*", "*.mkv"))
				if err != nil || len(files) != 0 {
					t.Fatalf("staged name still present at EOF: %v %v", files, err)
				}
			}
			if err := os.Remove(file); err != nil {
				t.Fatalf("original asset unavailable after completion: %v", err)
			}
		}
		pixels := decodePictures(t, video, 160, 96)
		for i := range video {
			frame := pixels[i*timingFrameBytes:]
			checkPixel(t, frame, 160, 8, 8, 16)
			if round == 1 || i >= 28 {
				checkPixel(t, frame, 160, 132, 80, int(camera[i*timingFrameBytes+80*160+132]))
			}
		}
		reader.Stop()
		waitActive(t, input, false)
		if p.Snapshot().PID != 0 {
			t.Fatal("encoder still live after unsubscription")
		}
		if files, err := filepath.Glob(filepath.Join(temp, "streambridge-filter-*")); err != nil || len(files) != 0 {
			t.Fatalf("encoder staging directory retained after idle: %v %v", files, err)
		}
	}
}
