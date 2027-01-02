//go:build !lite && !liteweb

package filter

import (
	"context"
	"math"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestOutputMotionPixelMaskAndIrregularPTS(t *testing.T) {
	// The chart has a blue marker in the region we cover. At 2x the black
	// mask occupies twice the width and height and remains black during pan.
	stamps := []int64{0, 9000, 36000, 65700, 90000, 130500, 180000}
	input := retimeAnimation(chart(t), 0, stamps...)
	spec := config.Filter{ID: "motion", Width: chartW, Height: chartH, BitrateKbps: 700,
		Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48}},
		Motion: &config.MotionPlayback{MotionTrack: config.MotionTrack{Version: 1, Frames: []config.MotionFrame{
			{AtMS: 0, X: .5, Y: .5, Zoom: 1},
			{AtMS: 1000, X: .25, Y: .25, Zoom: 2},
			{AtMS: 1800, X: .4, Y: .25, Zoom: 2},
		}}},
	}
	pictures := applyFilter(t, spec, input)
	pixels := decodePictures(t, pictures, chartW, chartH)
	if len(pictures) != len(stamps) {
		t.Fatalf("motion emitted %d pictures, want %d", len(pictures), len(stamps))
	}
	for i, picture := range pictures {
		if picture.PTS90k != stamps[i] || picture.DTS90k != stamps[i] {
			t.Fatalf("picture %d timestamps %d/%d, want %d", i, picture.PTS90k, picture.DTS90k, stamps[i])
		}
		frame := pixels[i*chartW*chartH*3/2:]
		for _, p := range [][2]int{{5, 5}, {8, 22}, {20, 24}} {
			if black := frame[p[1]*chartW+p[0]]; black > 30 {
				t.Fatalf("picture %d privacy luma at %v: %d", i, p, black)
			}
		}
		if i == 0 || i == 4 {
			luma := frame[20*chartW+62]
			if i == 0 && luma <= 35 || i == 4 && luma > 30 {
				t.Errorf("picture %d scaled mask luma %d", i, luma)
			}
		}
	}
}

func TestOutputMotionResumesAfterEncoderDiscontinuity(t *testing.T) {
	units := chart(t)
	spec := config.Filter{ID: "motion", Width: chartW, Height: chartH, BitrateKbps: 700,
		Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48}},
		Motion: &config.MotionPlayback{Epoch: 7, MotionTrack: config.MotionTrack{Version: 1, Frames: []config.MotionFrame{
			{AtMS: 0, X: .5, Y: .5, Zoom: 1},
			{AtMS: 1000, X: .25, Y: .25, Zoom: 2},
			{AtMS: 1800, X: .4, Y: .25, Zoom: 2},
		}}},
	}
	// A single encoder at the same source PTS supplies the reference.
	// The last IDR skips past the terminal point altogether.
	const origin = int64(1 << 32)
	const pictureBytes = chartW * chartH * 3 / 2
	offsets := []int64{0, 65700, 105300, 152100, 198000}
	want := decodePictures(t, applyFilter(t, spec, retimeAnimation(units, 0, offsets[:len(offsets)-1]...)), chartW, chartH)
	base := spec
	base.Motion = nil
	want = append(want, decodePictures(t, applyFilter(t, base, units), chartW, chartH)[:pictureBytes]...)

	ctx, cancel := context.WithCancel(t.Context())
	input, output := media.NewFanout(24), media.NewFanout(24)
	viewer, ok := output.SubscribeUnits(ctx)
	if !ok {
		cancel()
		t.Fatal("output subscription failed")
	}
	var processing Processing
	done := make(chan struct{})
	go func() {
		defer close(done)
		processing.RunLimitedWithClock(ctx, spec, input, output, nil, nil)
	}()
	defer func() {
		viewer.Stop()
		cancel()
		<-done
	}()
	waitActive(t, input, true)
	var replay []media.AccessUnit
	for _, offset := range offsets {
		firstPTS := origin + offset
		for i, unit := range retimeAnimation(units, firstPTS, 0, 9000, 18000, 27000) {
			unit.Received = time.Now()
			unit.Discontinuity = i == 0
			if err := input.PublishUnit(unit); err != nil {
				t.Fatal(err)
			}
		}
		for {
			unit := nextUnit(t, viewer)
			if unit.PTS90k < firstPTS {
				continue
			}
			if unit.PTS90k != firstPTS || unit.DTS90k != firstPTS || !unit.Discontinuity || !unit.Random {
				t.Fatalf("expected recovery IDR at %d, got PTS/DTS %d/%d, discontinuity %t, IDR %t", firstPTS, unit.PTS90k, unit.DTS90k, unit.Discontinuity, unit.Random)
			}
			replay = append(replay, unit)
			break
		}
	}
	if snapshot := processing.Snapshot(); snapshot.Starts != uint64(len(replay)) {
		t.Fatalf("expected one initial encoder and %d restarts, got %d starts", len(replay)-1, snapshot.Starts)
	}
	// The reader may run before the worker reports terminal progress. Read
	// the following picture to ensure the first report is observable.
	nextUnit(t, viewer)
	if started, completed := processing.MotionProgress(spec.Motion.Epoch); !started || !completed {
		t.Fatalf("motion progress at terminal IDR: started %t, completed %t", started, completed)
	}
	for i := range replay {
		pixels := decodePictures(t, replay[i:i+1], chartW, chartH)
		reference := want[i*pictureBytes : (i+1)*pictureBytes]
		var lumaDifference float64
		for index := range chartW * chartH {
			lumaDifference += math.Abs(float64(pixels[index]) - float64(reference[index]))
		}
		if difference := lumaDifference / (chartW * chartH); difference > 2 {
			t.Errorf("restart %d at %d ticks: mean luma difference %.2f", i, offsets[i], difference)
		}
		if black := pixels[20*chartW+5]; black > 30 {
			t.Errorf("restart %d: privacy luma %d", i, black)
		}
	}
	viewer.Stop()
	waitActive(t, input, false)
	cancel()
	<-done
	if processing.Snapshot().PID != 0 {
		t.Fatal("recovering encoder held after shutdown")
	}
}
