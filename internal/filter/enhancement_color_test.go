//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
	"streambridge/internal/media"
)

func TestEnhancementFragmentedPPM(t *testing.T) {
	meter := enhance.New(&config.Enhancement{Mode: "analyze", AutoColor: true})
	w := newEnhancementProbe(meter, new(errorLog), true)
	frame := append([]byte("P6\n64 36\n255\n"), bytes.Repeat([]byte{120, 120, 120}, enhance.Pixels)...)
	for _, chunk := range []int{1, 7, 2048} {
		for data := frame; len(data) != 0; {
			n, err := w.Write(data[:min(chunk, len(data))])
			if err != nil || n == 0 {
				t.Fatal("PPM writer failed")
			}
			data = data[n:]
		}
	}
	if s := meter.Snapshot(); s.Samples != 3 || s.Mean != 120 || s.Color.State != "monochrome" || !bytes.Equal(w.sample, make([]byte, len(w.sample))) {
		t.Fatalf("fragmented RGB samples: %+v", s)
	}
}

// Two gray levels with a moving marker, first under a warm light, then a
// cool light. The 2 Hz source clock is accelerated relative to wall time.
func colorSequence(t *testing.T) []media.AccessUnit {
	t.Helper()
	const ySize = chartW * chartH
	var raw bytes.Buffer
	for i := range 56 {
		frame := make([]byte, ySize*3/2)
		for j := range ySize {
			frame[j] = byte(84 + 80*(j/(ySize/2)))
		}
		for y := range 12 {
			for x := range 12 {
				frame[(52+y)*chartW+x+12*(i%15)] = 208
			}
		}
		delta := 7
		if i >= 20 {
			delta = -7
		}
		for j := range ySize / 4 {
			frame[ySize+j], frame[ySize*5/4+j] = byte(128-delta), byte(128+delta)
		}
		raw.Write(frame)
	}
	cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", "192x128", "-r", "2", "-i", "pipe:0",
		"-an", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-qp", "1", "-bf", "0", "-g", "10",
		"-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1")
	cmd.Stdin = &raw
	var frames []media.AccessUnit
	err := readVideo(bytes.NewReader(runCommand(t, cmd)), func(u media.AccessUnit) error {
		frames = append(frames, u)
		return nil
	})
	if !errors.Is(err, io.EOF) || len(frames) != 56 {
		t.Fatalf("color sequence: %d frames, %v", len(frames), err)
	}
	return frames
}

func TestEnhancementLiveColorCorrection(t *testing.T) {
	input := colorSequence(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	source, target := media.NewFanout(64), media.NewFanout(64)
	viewer, _ := target.SubscribeUnits(ctx)
	defer viewer.Stop()
	var p Processing
	spec := config.Filter{ID: "balance", Enhancement: &config.Enhancement{Mode: "auto", AutoColor: true, SampleSeconds: 1, Strength: new(100)},
		Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 32}}}
	done := make(chan struct{})
	go func() { defer close(done); p.RunLimitedWithClock(ctx, spec, source, target, nil, nil) }()
	defer func() { stop(); <-done }()
	for !source.Active() {
		if ctx.Err() != nil {
			t.Fatal("worker missing")
		}
		time.Sleep(time.Millisecond)
	}
	for i, u := range input {
		if i == 46 {
			if c := p.Snapshot().Enhancement.Color; c.State != "cool" || c.Correction != 8 {
				t.Fatalf("cold cast did not converge: %+v", c)
			}
			e := *spec.Enhancement
			e.Mode = "analyze"
			p.SetEnhancement(&e)
		}
		u.Received = time.Now()
		if err := source.PublishUnit(u); err != nil {
			t.Fatal(err)
		}
		// Require feedback from stderr before advancing by several more samples.
		for i >= 4 && p.output.Load() < uint64(i-3) {
			if ctx.Err() != nil {
				t.Fatalf("no output for frame %d, %+v", i, p.Snapshot())
			}
			time.Sleep(time.Millisecond)
		}
	}
	var frames []media.AccessUnit
	for frame := range viewer.Frames(ctx) {
		frames = append(frames, *frame.Unit)
		if len(frames) == 54 {
			break
		}
	}
	s := p.Snapshot()
	if len(frames) != 54 || s.Starts != 1 || s.Enhancement == nil || s.Enhancement.Samples < 26 || s.Enhancement.Color.Correction != 0 {
		t.Fatalf("frames=%d encoder=%+v status=%+v", len(frames), s, s.Enhancement)
	}
	const ySize = chartW * chartH
	const size = ySize * 3 / 2
	pixels := decodePictures(t, frames, chartW, chartH)
	chroma := func(i int) (int, int) {
		pos := i*size + ySize + 44*chartW/2 + 40
		return int(pixels[pos]), int(pixels[pos+ySize/4])
	}
	for i, u := range frames {
		if u.PTS90k != int64(i)*45000 || u.DTS90k != u.PTS90k {
			t.Fatalf("frame %d PTS %d DTS %d", i, u.PTS90k, u.DTS90k)
		}
		checkPixel(t, pixels[i*size:], chartW, 10, 10, 16)
		if i > 0 && bytes.Equal(pixels[(i-1)*size+52*chartW:(i-1)*size+64*chartW], pixels[i*size+52*chartW:i*size+64*chartW]) {
			t.Fatalf("frozen marker at %d", i)
		}
	}
	for _, i := range []int{0, 19, 39, 53} {
		u, v := chroma(i)
		t.Logf("frame %d U/V = %d/%d", i, u, v)
		if i == 0 && (u > 123 || v < 133) || i == 53 && (u < 133 || v > 123) {
			t.Errorf("neutral modes changed the source at %d", i)
		}
		if (i == 19 || i == 39) && (u < 124 || u > 132 || v < 124 || v > 132) {
			t.Errorf("automatic correction did not converge at %d", i)
		}
	}
}
