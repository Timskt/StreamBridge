//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestGBLiveAppearanceSequence(t *testing.T) {
	runGBVideoScene(t, gbVideoScene{width: 320, height: 180, playback: "once", audio: "camera", liveSequence: true})
}

func makeGBLiveSequence(t *testing.T, dir string, layers []config.FilterLayer, soak *gbLiveSoak) []config.FilterLayer {
	t.Helper()
	const imageFile = "marker.png"
	marker := image.NewGray(image.Rect(0, 0, 32, 32))
	for i := range marker.Pix {
		marker.Pix[i] = 255
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, imageFile), encoded.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	imageLayer := func(x int, rule config.AppearanceRule) config.FilterLayer {
		return config.FilterLayer{Type: "image", File: imageFile, X: x, Y: 32, Width: 32, Height: 32, Appearance: &rule}
	}
	layers[0].Appearance.Mode = "live_duration"
	welcome, noticeAt, notice, insertAt, outro := 2, 3, 2, 6, 2
	var output *config.AppearanceOutput
	if soak != nil {
		welcome, noticeAt, notice, insertAt, outro = soak.welcome, soak.noticeAt, soak.notice, soak.insertAt, soak.outro
		output = &config.AppearanceOutput{Protocol: "gb28181", ID: "gb"}
	}
	layers[0].Appearance.LiveDuration = &config.AppearanceLiveDuration{AfterSeconds: insertAt, Output: output}
	return []config.FilterLayer{
		imageLayer(32, config.AppearanceRule{ID: "welcome", Mode: "live_start", DurationSeconds: welcome}),
		imageLayer(96, config.AppearanceRule{ID: "notice", Mode: "live_duration", LiveDuration: &config.AppearanceLiveDuration{AfterSeconds: noticeAt}, DurationSeconds: notice}),
		layers[0],
		imageLayer(224, config.AppearanceRule{ID: "outro", Mode: "after_playback", AfterRule: layers[0].Appearance.ID, DurationSeconds: outro}),
		layers[1],
	}
}

func verifyGBLiveSequenceIdle(t *testing.T, gateway *Gateway, branch *variant, insert string) {
	t.Helper()
	gateway.mu.Lock()
	defer gateway.mu.Unlock()
	if branch.appearanceWatch != nil || branch.director.liveClock != nil || branch.director.timer != nil {
		t.Fatal("completed programme retained its delivery clock, scheduler or timer")
	}
	if branch.appearanceEpoch != 4 {
		t.Fatalf("want exactly one activation per appearance, got %d", branch.appearanceEpoch)
	}
	encoding := branch.processingStatus()
	queue := encoding.InputQueue
	if encoding.PID == 0 || encoding.Starts == 0 || encoding.Starts > 8 || queue.Overflows != 0 || queue.ExpiredFrames != 0 || queue.DroppedFrames != 0 {
		t.Fatalf("unexpected encoder restart or lost input: %+v", encoding)
	}
	t.Logf("restored encoder: %d starts, %d frames in, %d out, %d skipped, peak queue %d frames / %d bytes, %.2f MiB RSS",
		encoding.Starts, encoding.InputFrames, encoding.OutputFrames, encoding.SkippedFrames, queue.PeakFrames, queue.PeakBytes, encoding.RSSMiB)
	for _, id := range []string{"welcome", "notice", insert, "outro"} {
		state := branch.appearances[id]
		if state == nil || state.active || state.epoch == 0 {
			t.Fatalf("appearance %q did not finish", id)
		}
		if id == insert && state.reason != "playback_ended" {
			t.Fatalf("insertion stopped for %q", state.reason)
		}
		if (id == "notice" || id == insert) && (state.live == nil || state.live.runs != 1) {
			t.Fatalf("appearance %q did not run exactly once", id)
		}
	}
}

func decodeGBScenePictures(t *testing.T, ctx context.Context, ffmpeg string, program []byte, frames, frameSize int) []byte {
	t.Helper()
	decoder := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0", "-map", "0:v:0",
		"-vsync", "0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = bytes.NewReader(program)
	pictures, err := decoder.Output()
	if e, ok := err.(*exec.ExitError); ok {
		t.Fatalf("decode the single RTP/PS dialog: %s (%v)", bytes.TrimSpace(e.Stderr), err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(pictures) != frames*frameSize {
		t.Fatalf("PS decoder produced %d frames from %d video markers", len(pictures)/frameSize, frames)
	}
	return pictures
}

func verifyGBLiveSequence(t *testing.T, ctx context.Context, ffmpeg string, program []byte, video, audio []gbSceneStamp, clipFrames int) {
	t.Helper()
	const width, height = 320, 180
	const frameSize = width * height * 3 / 2
	pictures := decodeGBScenePictures(t, ctx, ffmpeg, program, len(video), frameSize)
	const (
		camera = iota
		welcome
		notice
		insertion
		outro
		restored
	)
	var seen [restored + 1]int
	var firstAt [restored + 1]time.Duration
	var lastPhase, lastVisible, restoredChanges int
	var previous byte
	var gap, ptsGap, audioGap, skew time.Duration
	for i, stamp := range video {
		frame := pictures[i*frameSize : (i+1)*frameSize]
		if frame[8*width+8] > 24 {
			t.Fatalf("privacy mask missing from decoded frame %d", i)
		}
		luma := frame[90*width+160]
		phase := camera
		switch {
		case luma >= 130:
			phase = insertion
			want := 155 + 2*seen[insertion]
			if diff := int(luma) - want; diff < -4 || diff > 4 {
				t.Fatalf("inserted frame %d is out of order: Y=%d want=%d", seen[insertion], luma, want)
			}
		case frame[48*width+48] > 200:
			phase = welcome
		case frame[48*width+112] > 200:
			phase = notice
		case frame[48*width+240] > 200:
			phase = outro
		case lastVisible >= outro:
			phase = restored
			if luma != previous {
				restoredChanges++
			}
		}
		if phase != camera {
			if phase < lastVisible || phase > lastVisible+1 || seen[phase] != 0 && phase != lastPhase {
				t.Fatalf("repeated or out-of-order appearance at frame %d: phase %d, previous %d, counts %v", i, phase, lastVisible, seen)
			}
			lastVisible = phase
		}
		if seen[phase] == 0 {
			firstAt[phase] = stamp.at.Sub(video[0].at)
		}
		seen[phase]++
		lastPhase, previous = phase, luma
		if i != 0 {
			step := int32(stamp.pts - video[i-1].pts)
			if step <= 0 {
				t.Fatalf("video RTP time regressed at frame %d by %d ticks", i, step)
			}
			gap = max(gap, stamp.at.Sub(video[i-1].at))
			ptsGap = max(ptsGap, gbSceneDuration(step))
		}
	}
	if seen[welcome] < 10 || seen[notice] < 10 || seen[insertion] != clipFrames || seen[outro] < 10 || restoredChanges < 12 {
		t.Fatalf("programme did not deliver every phase: frames %v, first times %v, restored changes %d", seen, firstAt, restoredChanges)
	}
	if firstAt[notice] < 2900*time.Millisecond || firstAt[insertion] < 5900*time.Millisecond || firstAt[outro] < firstAt[insertion]+1500*time.Millisecond {
		t.Fatalf("programme fired before enough output: phase times %v", firstAt)
	}
	for i := 1; i < len(audio); i++ {
		delta := int32(audio[i].pts - audio[i-1].pts)
		if delta <= 0 {
			t.Fatalf("G.711 RTP time regressed at packet %d by %d ticks", i, delta)
		}
		audioGap = max(audioGap, gbSceneDuration(delta))
	}
	if len(audio) < len(video) {
		t.Fatalf("G.711 was interrupted: %d packets for %d video frames", len(audio), len(video))
	}
	for i, j := 1, 0; i < len(video)-1; i++ {
		for j+1 < len(audio) && int32(audio[j+1].pts-video[i].pts) <= 0 {
			j++
		}
		distance := gbSceneAbs(int32(audio[j].pts - video[i].pts))
		if j+1 < len(audio) {
			distance = min(distance, gbSceneAbs(int32(audio[j+1].pts-video[i].pts)))
		}
		skew = max(skew, gbSceneDuration(distance))
	}
	if gap > 1500*time.Millisecond || ptsGap > 1250*time.Millisecond || audioGap > 1250*time.Millisecond || skew > 120*time.Millisecond {
		t.Fatalf("programme continuity: longest arrival/PTS %s/%s, longest audio PTS gap %s, nearest A/V PTS skew %s", gap, ptsGap, audioGap, skew)
	}
	t.Logf("same TCP dialog and one camera PLAY: decoded frames per phase %v, first phase times %v, longest arrival/PTS %s/%s, G.711 %d packets max PTS gap %s, nearest A/V skew %s", seen, firstAt, gap, ptsGap, len(audio), audioGap, skew)
}
