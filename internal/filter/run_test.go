//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func waitActive(t *testing.T, input *media.Fanout, want bool) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for input.Active() != want {
		select {
		case <-input.Changes():
		case <-deadline:
			t.Fatalf("upstream active=%t, want %t", input.Active(), want)
		}
	}
}

func TestAdaptiveReopenAfterVideoExpiry(t *testing.T) {
	units := sample(t, media.CodecH264, "160x96", 12, 0, 25)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := media.NewLimitedFanout(media.Limits{QueueSize: 64, MaxAge: 2 * time.Second})
	output := media.NewFanout(64)
	spec := config.Filter{ID: "shared", Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 32}}}
	var p Processing
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.RunLimitedWithClock(ctx, spec, input, output, nil, nil)
	}()
	viewer, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("first subscription failed")
	}
	waitActive(t, input, true)
	play := func() {
		t.Helper()
		for _, unit := range units {
			unit.Received = time.Now()
			if err := input.PublishUnit(unit); err != nil {
				t.Fatal(err)
			}
		}
		first := nextUnit(t, viewer)
		for !first.Discontinuity {
			first = nextUnit(t, viewer)
		}
		if !first.Random {
			t.Fatal("start requires IDR")
		}
	}
	play()
	if p.Snapshot().Adaptive {
		t.Fatal("initial start should preserve full rate")
	}
	// Force recovery while the first encoder is running.
	stale := units[1]
	stale.Received = time.Now().Add(-3 * time.Second)
	if err := input.PublishUnit(stale); err != nil {
		t.Fatal(err)
	}
	play()
	if got := p.Snapshot(); !got.Adaptive || got.Starts != 2 || got.InputQueue.DroppedVideo == 0 {
		t.Fatalf("missing adaptive recovery: %+v", got)
	}
	viewer.Stop()
	waitActive(t, input, false)
	viewer, ok = output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("second subscription failed")
	}
	defer viewer.Stop()
	waitActive(t, input, true)
	play()
	if got := p.Snapshot(); !got.Adaptive || got.Starts != 3 {
		t.Fatalf("reopening required another loss: %+v", got)
	}
	cancel()
	<-done
	if input.Active() || p.Snapshot().PID != 0 {
		t.Fatal("encoder or input held after shutdown")
	}
}

func TestLiveFilter(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		codec                 media.Codec
		rate, bframes, frames int
		size                  string
		mute                  bool
	}{
		{"HEVC", media.CodecH265, 25, 2, 35, "320x240", false},
		{"AVC", media.CodecH264, 30, 2, 36, "384x216", true},
		{"low-rate", media.CodecH264, 1, 0, 10, "96x64", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units := sample(t, tc.codec, tc.size, tc.frames, tc.bframes, tc.rate)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			spec := config.Filter{ID: "live", Width: 160, Height: 96, Mute: tc.mute}
			input := media.NewLimitedFanout(media.Limits{QueueSize: 256, MaxSessions: 1})
			output := media.NewFanout(256)
			input.SetAudioFormat(media.CodecG711A, 8000, 1)
			done := make(chan struct{})
			go func() { defer close(done); Run(ctx, spec, input, output) }()
			time.Sleep(10 * time.Millisecond)
			if input.Active() {
				t.Fatal("encoder pulled upstream without a viewer")
			}
			sub, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			ps := output.Subscribe(ctx)
			waitActive(t, input, true)
			// Joining a GOP cannot trigger publication before a random AU.
			input.PublishUnit(media.AccessUnit{Codec: tc.codec, NALUs: [][]byte{{1}}})
			origin := units[0].PTS90k
			audio := bytes.Repeat([]byte{0x55}, 160)
			started := time.Now()
			firstFrame := -1
			var received []media.AccessUnit
			collect := func() {
				for len(sub.C) > 0 {
					f := <-sub.C
					if firstFrame < 0 && f.Unit.IsVideo() {
						firstFrame = len(received)
					}
					received = append(received, *f.Unit)
					f.Release()
				}
			}
			firstInputCount := 0
			for i, u := range units {
				u.Received = time.Now()
				input.PublishUnit(u)
				pts := origin + int64(i)*90000/int64(tc.rate)
				input.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Payload: audio, PTS90k: pts, DTS90k: pts, Received: time.Now()})
				time.Sleep(15 * time.Millisecond)
				collect()
				if firstFrame >= 0 && firstInputCount == 0 {
					firstInputCount = i + 1
					t.Logf("first output after %d input frames, %s", firstInputCount, time.Since(started))
				}
			}
			time.Sleep(100 * time.Millisecond)
			collect()
			if firstFrame != 0 || !received[0].Random || !received[0].Discontinuity || received[0].PTS90k != origin {
				t.Fatalf("first video index=%d, output count=%d", firstFrame, len(received))
			}
			videos, audios := 0, 0
			var latest int64
			var maxSkew int64
			for _, u := range received {
				if u.IsAudio() {
					if !bytes.Equal(u.Payload, audio) {
						t.Fatal("G.711 content changed")
					}
					audios++
					maxSkew = max(maxSkew, u.PTS90k-latest, latest-u.PTS90k)
				} else {
					if u.PTS90k <= latest || u.DTS90k != u.PTS90k || u.Codec != media.CodecH264 {
						t.Fatalf("bad filtered PTS=%d, previous=%d", u.PTS90k, latest)
					}
					latest = u.PTS90k
					videos++
				}
			}
			t.Logf("videos %d/%d audio %d max skew %dms", videos, len(units), audios, maxSkew/90)
			if videos < tc.frames-tc.bframes-3 || (audios > 0) == tc.mute || maxSkew > 90000/int64(tc.rate)+90 || len(ps.C) != len(received) {
				t.Fatalf("continuity or sync failed, video=%d audio=%d PS=%d", videos, audios, len(ps.C))
			}
			if (output.AudioCodec() == media.CodecG711A) == tc.mute {
				t.Fatal("wrong audio format")
			}
			// Keep the same readers through recovery, starting at an IDR.
			retryPTS := origin + 90000*30
			for i, u := range units {
				u.Received = time.Now()
				u.Discontinuity = i == 0
				u.PTS90k += retryPTS - origin
				u.DTS90k += retryPTS - origin
				input.PublishUnit(u)
			}
			select {
			case f := <-sub.C:
				if !f.Random || !f.Discontinuity || f.Unit.PTS90k != retryPTS {
					t.Fatalf("recovery did not start on new IDR: pts=%d", f.Unit.PTS90k)
				}
				f.Release()
			case <-time.After(2 * time.Second):
				t.Fatal("recovery timed out")
			}
			sub.Stop()
			if !input.Active() {
				t.Fatal("stopped before final viewer left")
			}
			ps.Stop()
			waitActive(t, input, false)
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("child did not stop")
			}
		})
	}
}

func TestFilterSingleRandomAccessPicture(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			// Generate predicted pictures and feed them one second apart across the PS wrap.
			units := sample(t, codec, "320x192", 4, 0, 25)
			if len(units) != 4 || !units[0].Random || units[1].Random {
				t.Fatal("expected an IDR and predicted pictures")
			}
			ctx, cancel := context.WithCancel(t.Context())
			input, output := media.NewFanout(8), media.NewFanout(8)
			reader, ok := output.SubscribeUnits(ctx)
			if !ok {
				cancel()
				t.Fatal("cannot subscribe")
			}
			done := make(chan struct{})
			go func() { defer close(done); Run(ctx, config.Filter{ID: "slow", Width: 160, Height: 96}, input, output) }()
			defer func() { cancel(); reader.Stop(); <-done }()
			waitActive(t, input, true)
			for i, unit := range units {
				unit.PTS90k = 1<<33 + int64(i-1)*90000
				unit.DTS90k = unit.PTS90k
				unit.Received = time.Now()
				if err := input.PublishUnit(unit); err != nil {
					t.Fatal(err)
				}
				select {
				case frame := <-reader.C:
					valid := frame.Unit != nil && frame.Unit.PTS90k == unit.PTS90k && (i != 0 || frame.Random)
					frame.Release()
					if !valid {
						t.Fatalf("invalid picture %d", i)
					}
					t.Logf("picture %d latency %s", i, time.Since(unit.Received))
				case <-time.After(900 * time.Millisecond):
					t.Fatalf("picture %d needs another input AU", i)
				}
			}
		})
	}
}
