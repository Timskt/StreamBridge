//go:build !lite && !liteweb

package assets

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStoryboardPacketIndex(t *testing.T) {
	packets := []string{
		"pts_time=12.4000|flags=K_", "flags=K__|pts_time=10.1004", "pts_time=10.1002|flags=K_",
		"pts_time=9.000|flags=K_", "pts_time=12.500|flags=K_", "pts_time=10.500|flags=KD",
		"pts_time=11.000|flags=KC", "pts_time=11.500|flags=__", "pts_time=12.000|flags=__",
		"pts_time=+Inf|flags=K_", "pts_time=NaN|flags=K_", "pts_time=N/A|flags=K_", "",
	}
	got, err := parseStoryboardKeys(strings.NewReader(strings.Join(packets, "\n")), 10.1, 2400)
	if err != nil || !slices.Equal(got, []int{0, 2300}) {
		t.Fatalf("keyframes %v, error %v", got, err)
	}
	for _, tooMuch := range []string{strings.Repeat("x", 1025), strings.Repeat("pts_time=0|flags=K_\n", storyboardMaxKeys+1)} {
		if _, err := parseStoryboardKeys(strings.NewReader(tooMuch), 0, 1000); !errors.Is(err, ErrProbeFailed) {
			t.Fatal("oversize keyframe index accepted")
		}
	}
}

func storyboardCatalog(t *testing.T) (string, *Catalog) {
	t.Helper()
	for _, command := range []string{"ffmpeg", "ffprobe"} {
		path, err := exec.LookPath(command)
		if err != nil {
			t.Skipf("local %s unavailable", command)
		}
		t.Setenv("STREAMBRIDGE_"+strings.ToUpper(command), path)
	}
	dir := t.TempDir()
	catalog, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { catalog.Close() })
	return dir, catalog
}

func checkedStoryboard(t *testing.T, catalog *Catalog, name string) Storyboard {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	key, rev, err := catalog.StoryboardFingerprint(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	result, err := catalog.BuildStoryboard(ctx, key, rev)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: generated %d images for %dms clip with %d keys in %s", name, len(result.Frames), result.DurationMS, len(result.KeyframesMS), time.Since(start))
	return result
}

func storyboardPixel(t *testing.T, frame StoryboardFrame, x int) color.RGBA {
	t.Helper()
	picture, err := jpeg.Decode(bytes.NewReader(frame.JPEG))
	if err != nil || picture.Bounds() != image.Rect(0, 0, StoryboardWidth, StoryboardHeight) {
		t.Fatalf("thumbnail at %dms has invalid format or dimensions", frame.AtMS)
	}
	return color.RGBAModel.Convert(picture.At(x, StoryboardHeight/2)).(color.RGBA)
}

func TestStoryboardVideoSamplesAndPresentationClock(t *testing.T) {
	dir, catalog := storyboardCatalog(t)
	staging := t.TempDir()
	t.Setenv("TMPDIR", staging)
	// Long audio, B frames, reordered packets and non-zero start times must
	// still index the video track from its own first displayed frame.
	args := []string{"-v", "error", "-filter_threads", "1", "-filter_complex_threads", "1"}
	for _, shade := range []string{"red", "lime", "blue"} {
		args = append(args, "-f", "lavfi", "-i", "color="+shade+":size=320x180:rate=10:duration=1.2")
	}
	path := filepath.Join(dir, "rgb.mp4")
	args = append(args, "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=5", "-filter_complex", "[0:v][1:v][2:v]concat=n=3:v=1:a=0",
		"-c:a", "aac", "-g", "10", "-sc_threshold", "0", "-c:v", "libx264", "-threads", "1", "-bf", "2", "-pix_fmt", "yuv420p", path)
	if err := exec.CommandContext(t.Context(), "ffmpeg", args...).Run(); err != nil {
		t.Skipf("FFmpeg test sample needs libx264 and AAC: %v", err)
	}
	for _, ext := range []string{"mp4", "mkv", "ts"} {
		t.Run(ext, func(t *testing.T) {
			name := "rgb." + ext
			if ext != "mp4" {
				if err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-i", path, "-c", "copy", "-output_ts_offset", "2", filepath.Join(dir, name)).Run(); err != nil {
					t.Fatal(err)
				}
			}
			strip := checkedStoryboard(t, catalog, name)
			if strip.Kind != "video" || strip.DurationMS != 3600 || len(strip.Frames) != 5 || !slices.Equal(strip.KeyframesMS, []int{0, 1000, 2000, 3000}) {
				t.Fatalf("unexpected video index: duration %dms, %v, %d frames", strip.DurationMS, strip.KeyframesMS, len(strip.Frames))
			}
			for i, channel := range []int{0, 0, 1, 2, 2} {
				frame := strip.Frames[i]
				pixel := storyboardPixel(t, frame, StoryboardWidth/2)
				if frame.AtMS != 875*i || []byte{pixel.R, pixel.G, pixel.B}[channel] < 200 {
					t.Errorf("sample %d at %dms: wrong pixels %v", i, frame.AtMS, pixel)
				}
			}
		})
	}
	if entries, err := os.ReadDir(staging); err != nil || len(entries) != 0 {
		t.Fatal("staged media retained after serving thumbnails")
	}
}

func TestStoryboardImageAlphaGeometryAndRevision(t *testing.T) {
	dir, catalog := storyboardCatalog(t)
	picture := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			alpha := byte(0)
			if x > 31 {
				alpha = 255
			}
			picture.SetNRGBA(x, y, color.NRGBA{255, 0, 0, alpha})
		}
	}
	for _, name := range []string{"square.png", "square.jpeg"} {
		var data bytes.Buffer
		if name == "square.png" {
			if err := png.Encode(&data, picture); err != nil {
				t.Fatal(err)
			}
		} else if err := jpeg.Encode(&data, picture, nil); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		strip := checkedStoryboard(t, catalog, name)
		if strip.Kind != "image" || len(strip.Frames) != 1 || len(strip.KeyframesMS) != 0 || strip.DurationMS != 0 {
			t.Fatal("unexpected still image timeline")
		}
		frame := strip.Frames[0]
		if storyboardPixel(t, frame, 60).R > 20 || storyboardPixel(t, frame, 100).R < 220 || storyboardPixel(t, frame, 145).R > 20 {
			t.Fatal("alpha, aspect ratio or letterbox incorrect")
		}
		key, rev, err := catalog.StoryboardFingerprint(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		key.digest[0] ^= 1
		if _, err := catalog.BuildStoryboard(t.Context(), key, rev); !errors.Is(err, ErrChanged) {
			t.Fatalf("staged asset hash mismatch returned %v", err)
		}
	}
}
