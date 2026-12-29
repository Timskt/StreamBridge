//go:build !lite && !liteweb

package composite

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

func TestCompositePreservesEmptySlotsAtNominalEncoderRate(t *testing.T) {
	const fps = 10
	units := sample(t, media.CodecH264, "testsrc2=", 5)
	spec := config.Composite{Sources: []string{"camera", "camera"}, Width: 320, Height: 96, FPS: fps}
	s, inputs := runConfig(t, filter.NewLimiter(1), spec)
	view, _ := s.output.SubscribeUnits(t.Context())
	defer view.Stop()
	waitFor(t, "low frame rate camera", inputs["camera"].Active)
	start := time.Now()
	for i, unit := range units {
		at := start.Add(time.Duration(i) * 40 * time.Millisecond)
		time.Sleep(time.Until(at))
		unit.Received = at
		inputs["camera"].PublishUnit(unit)
	}
	const count = 8
	// A 5 fps input occupies every second slot in the 10 fps output clock.
	pictures := readCompositePixels(t, view, 320, 96, count, 2*90000/fps)
	for i := 1; i < count; i++ {
		if bytes.Equal(pictures[i-1], pictures[i]) {
			t.Fatalf("adjacent output pictures %d and %d match", i-1, i)
		}
	}
}

func TestPictureInPictureMasksBeforeSharedCrop(t *testing.T) {
	units := sample(t, media.CodecH264, "testsrc2=", 20)
	mask := []config.CompositeRect{{WidthPercent: 50, HeightPercent: 100}}
	spec := config.Composite{
		Sources: []string{"camera", "camera"}, Width: 160, Height: 96, Layout: "free",
		TileTransforms: []config.CompositeTile{
			{PrivacyMasks: mask},
			{
				CompositeRect:    config.CompositeRect{XPercent: 50, YPercent: 50, WidthPercent: 50, HeightPercent: 50},
				CropWidthPercent: 50, MirrorHorizontal: true, PrivacyMasks: mask,
			},
		},
	}
	s, inputs := runConfig(t, filter.NewLimiter(1), spec)
	view, _ := s.output.SubscribeUnits(t.Context())
	defer view.Stop()
	waitFor(t, "camera subscription", inputs["camera"].Active)
	start := time.Now()
	for i, unit := range units {
		time.Sleep(max(time.Until(start.Add(time.Duration(i)*11*time.Millisecond)), 0))
		unit.Received = time.Now()
		inputs["camera"].PublishUnit(unit)
	}
	waitFor(t, "picture-in-picture output", func() bool { return s.Snapshot().VideoFrames >= 10 || s.Snapshot().Retries > 0 })
	if stats := s.Snapshot(); stats.VideoFrames < 10 || stats.Retries != 0 {
		t.Fatalf("picture-in-picture failed: %+v", stats)
	}
	const width, height, count = 160, 96, 8
	pictures := readCompositePixels(t, view, width, height, count, 0)
	for i, pixels := range pictures {
		for _, box := range [][4]int{{4, 4, 76, 92}, {90, 54, 150, 90}} {
			if brightness(pixels, width, box) > 5 {
				t.Fatalf("frame %d exposes pixels in masked region %v", i, box)
			}
		}
		if brightness(pixels, width, [4]int{84, 4, 152, 42}) < 25 {
			t.Fatalf("frame %d lost the unmasked top-right quadrant", i)
		}
	}
	if bytes.Equal(pictures[0], pictures[count-1]) {
		t.Fatal("picture-in-picture froze")
	}
}

func TestDelayBufferSharesPayloadAndBoundsResourceUse(t *testing.T) {
	start := time.Now()
	tracks := []viewTrack{{"camera", 0}, {"camera", time.Second}, {"camera", 2 * time.Second}}
	buffer := newDelayBuffer(tracks, "camera")
	frames := make(chan picture, 16)
	for i := range 3 {
		unit := media.AccessUnit{Codec: media.CodecH264, Received: start.Add(time.Duration(i) * time.Second), PTS90k: int64(i) * 90000, NALUs: [][]byte{{byte(i)}}}
		if err := buffer.push(t.Context(), frames, unit); err != nil {
			t.Fatal(err)
		}
	}
	var first [3]*byte
	for len(frames) > 0 {
		frame := <-frames
		if frame.unit.PTS90k == 0 {
			if !frame.unit.Received.Equal(start.Add(tracks[frame.index].delay)) {
				t.Fatalf("track %d release time is incorrect", frame.index)
			}
			first[frame.index] = &frame.unit.NALUs[0][0]
		}
	}
	if first[0] == nil || first[0] != first[1] || first[0] != first[2] {
		t.Fatal("offset tracks did not share immutable access unit data")
	}
	if buffer.bytes != 2 || buffer.head != 1 || buffer.ring[0].size != 0 || buffer.ring[0].unit.NALUs != nil {
		t.Fatal("released entries retained their payload")
	}
	buffer = newDelayBuffer([]viewTrack{{"camera", time.Minute}}, "camera")
	large := make([]byte, 8<<20)
	for i := range 5 {
		err := buffer.push(t.Context(), frames, media.AccessUnit{Received: start, NALUs: [][]byte{large}})
		if i < 4 && err != nil || i == 4 && !errors.Is(err, errDelayBudget) {
			t.Fatalf("byte limit at entry %d: %v", i, err)
		}
	}
	buffer = newDelayBuffer([]viewTrack{{"camera", time.Minute}}, "camera")
	for i := range delayMaxFrames + 1 {
		err := buffer.push(t.Context(), frames, media.AccessUnit{Received: start, NALUs: [][]byte{{1}}})
		if i < delayMaxFrames && err != nil || i == delayMaxFrames && !errors.Is(err, errDelayBudget) {
			t.Fatalf("frame limit at entry %d: %v", i, err)
		}
	}
}

func TestDelayedCompositePlaysEarlierPicturesOnSharedTimeline(t *testing.T) {
	units := sample(t, media.CodecH264, "testsrc2=", 20)
	limiter := filter.NewLimiter(1)
	spec := config.Composite{
		Sources: []string{"camera", "camera"}, Width: 320, Height: 96, FPS: 10,
		TileTransforms: []config.CompositeTile{{}, {DelaySeconds: 1}},
	}
	s, inputs := runConfig(t, limiter, spec)
	view, _ := s.output.SubscribeUnits(t.Context())
	defer view.Stop()
	waitFor(t, "single delayed camera subscription", inputs["camera"].Active)
	start := time.Now()
	for i, unit := range units {
		// Capture time follows decode order, as for RTP with B-frames.
		at := start.Add(time.Duration(i) * 50 * time.Millisecond)
		time.Sleep(time.Until(at))
		unit.Received = at
		inputs["camera"].PublishUnit(unit)
	}
	const width, height, count = 320, 96, 14
	waitFor(t, "live and delayed frames", func() bool { return s.Snapshot().VideoFrames >= count || s.Snapshot().Retries > 0 })
	if stats := s.Snapshot(); stats.VideoFrames < count || stats.Retries != 0 {
		t.Fatalf("delayed composite failed: %+v", stats)
	}
	pictures := readCompositePixels(t, view, width, height, count, 90000/int64(spec.FPS))
	var original bytes.Buffer
	for _, unit := range units {
		original.Write(unit.AnnexB())
	}
	reference := ffmpeg(t, original.Bytes(), "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	const sourceFPS = 20
	tileWidth := width / 2
	for frame, picture := range pictures {
		for tile := range 2 {
			best, bestFrame := width*height*256, -1
			for i := range len(reference) / (tileWidth * height) {
				var difference int
				for y := range height {
					for x := range tileWidth {
						difference += absDiff(int(picture[y*width+x+tile*tileWidth]), int(reference[(i*height+y)*tileWidth+x]))
					}
				}
				if difference < best {
					best, bestFrame = difference, i
				}
			}
			want := (1-tile)*sourceFPS + frame*sourceFPS/spec.FPS
			if bestFrame != want || best > 24*tileWidth*height {
				t.Fatalf("picture %d tile %d most closely matches source frame %d, want %d (mean pixel difference %.2f)", frame, tile, bestFrame, want, float64(best)/float64(tileWidth*height))
			}
		}
	}
	t.Logf("%d decoded frames, max output gap %d ms", count, s.Snapshot().MaxInputGapMS)
	view.Stop()
	waitFor(t, "delayed composite idle cleanup", func() bool { return !inputs["camera"].Active() && limiter.Snapshot().Active == 0 })
}

func absDiff(a, b int) int { return max(a-b, b-a) }

func readCompositePixels(t *testing.T, view media.Subscriber, width, height, count int, step90k int64) [][]byte {
	t.Helper()
	var stream bytes.Buffer
	var last int64
	for i := range count {
		select {
		case frame := <-view.C:
			pts, discontinuity := frame.Unit.PTS90k, frame.Discontinuity
			stream.Write(frame.Unit.AnnexB())
			frame.Release()
			if i > 0 && (discontinuity || pts <= last) {
				t.Fatalf("frame %d has discontinuous timestamps", i)
			}
			if i > 0 && step90k > 0 && pts-last != step90k {
				t.Fatalf("frame %d PTS step is %d, want %d", i, pts-last, step90k)
			}
			last = pts
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for composite frame %d", i)
		}
	}
	data := ffmpeg(t, stream.Bytes(), "-f", "h264", "-i", "pipe:0", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	frameSize := width * height
	if len(data) != count*frameSize {
		t.Fatalf("decoded %d bytes, want %d", len(data), count*frameSize)
	}
	pictures := make([][]byte, count)
	for i := range pictures {
		pictures[i] = data[i*frameSize : (i+1)*frameSize]
	}
	return pictures
}

func brightness(pixels []byte, width int, box [4]int) int {
	x0, y0, x1, y1 := box[0], box[1], box[2], box[3]
	total := 0
	for y := y0; y < y1; y++ {
		for _, pixel := range pixels[y*width+x0 : y*width+x1] {
			total += int(pixel)
		}
	}
	return total / ((x1 - x0) * (y1 - y0))
}
