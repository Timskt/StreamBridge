//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func nextUnit(t *testing.T, sub media.Subscriber) media.AccessUnit {
	t.Helper()
	select {
	case f := <-sub.C:
		defer f.Release()
		if f.Unit == nil {
			t.Fatal("missing subscriber unit")
		}
		return *f.Unit
	case <-time.After(3 * time.Second):
		t.Fatal("subscriber timed out")
	}
	return media.AccessUnit{}
}

func TestStandbyDuringOutage(t *testing.T) {
	units := sample(t, media.CodecH264, "160x96", 10, 0, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input, output := media.NewFanout(64), media.NewFanout(64)
	spec := config.Filter{ID: "mask", PlaceholderSeconds: 1, Layers: []config.FilterLayer{{Type: "mask", Width: 60, Height: 96}}}
	sub, _ := output.SubscribeUnits(ctx)
	defer sub.Stop()
	ps := output.Subscribe(ctx)
	defer ps.Stop()
	done := make(chan struct{})
	limit := NewLimiter(1)
	go func() { defer close(done); RunLimited(ctx, spec, input, output, limit) }()
	waitActive(t, input, true)
	for _, u := range units {
		input.PublishUnit(u)
	}
	before := nextUnit(t, sub)
	if !before.Random {
		t.Fatal("initial picture is not IDR")
	}
	other := startFake(t, limit, "other")
	viewer := other.output.Subscribe(ctx)
	waitLimit(t, limit, LimitSnapshot{Max: 1, Active: 1, Waiting: 1})
	var idle media.AccessUnit
	for !idle.Discontinuity {
		idle = nextUnit(t, sub)
	}
	if !idle.Random || idle.PTS90k <= before.PTS90k {
		t.Fatal("missing standby IDR")
	}
	waitActive(t, other.input, true)
	waitLimit(t, limit, LimitSnapshot{Max: 1, Active: 1, Waiting: 1})
	if input.Active() {
		t.Fatal("standby should yield the encoding slot to the queued template")
	}
	select {
	case f := <-ps.C:
		if !f.Discontinuity || !f.Random || f.Timestamp90k != uint32(idle.PTS90k) {
			t.Fatal("stale queued video")
		}
		f.Release()
	case <-time.After(time.Second):
		t.Fatal("missing standby PS")
	}
	repeated := nextUnit(t, sub)
	if repeated.PTS90k-idle.PTS90k != 90000 || !repeated.Random || repeated.Discontinuity || !bytes.Equal(idle.AnnexB(), repeated.AnnexB()) {
		t.Fatal("standby should repeat the same IDR every second")
	}
	viewer.Stop()
	waitActive(t, input, true)
	// P pictures cannot restart playback, and a reset source clock must be
	// rebased to the already published synthetic time on the next keyframe.
	input.PublishUnit(units[1])
	for _, u := range units {
		input.PublishUnit(u)
	}
	resumed := nextUnit(t, sub)
	if !resumed.Random || !resumed.Discontinuity || resumed.PTS90k <= repeated.PTS90k || bytes.Equal(resumed.AnnexB(), idle.AnnexB()) {
		t.Fatalf("bad standby recovery PTS %d after %d", resumed.PTS90k, repeated.PTS90k)
	}
	for _, u := range []media.AccessUnit{before, idle, resumed} {
		command := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-frames:v", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
		command.Stdin = bytes.NewReader(u.AnnexB())
		decoded := runCommand(t, command)
		if len(decoded) != 160*96 || decoded[48*160+36] > 16 {
			t.Fatal("privacy mask missing")
		}
		if (u.PTS90k == idle.PTS90k) != (decoded[48*160+100] < 16) {
			t.Fatal("wrong standby background")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("standby failed to stop")
	}
	waitLimit(t, limit, LimitSnapshot{Max: 1})
}

func TestStandbyOnPrivacyFailure(t *testing.T) {
	units := sample(t, media.CodecH264, "160x96", 5, 0, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input, output := media.NewFanout(64), media.NewFanout(64)
	spec := config.Filter{ID: "privacy", PlaceholderSeconds: 1, Layers: []config.FilterLayer{{Type: "mask", Width: 160, Height: 120}}}
	sub, _ := output.SubscribeUnits(ctx)
	defer sub.Stop()
	go Run(ctx, spec, input, output)
	waitActive(t, input, true)
	for _, u := range units {
		input.PublishUnit(u)
	}
	u := nextUnit(t, sub)
	info, err := inspect(u, videoInfo{})
	if err != nil || info.width != 640 || info.height != 360 || !u.Discontinuity || !u.Random {
		t.Fatal("out-of-bounds mask exposed source or blocked standby")
	}
}
