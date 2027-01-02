//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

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

func TestStandbyRecoveryAdvancesProgramClock(t *testing.T) {
	video := sample(t, media.CodecH264, "160x96", 2, 0, 25)
	for _, tc := range []struct {
		name           string
		last, restored int64
	}{
		{"same millisecond", 611910, 611921},
		{"next millisecond", 611999, 612000},
		{"reset clock", 611910, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := media.NewFanout(8)
			ps := output.Subscribe(t.Context())
			defer ps.Stop()
			read := func(streamID byte) (uint32, uint64) {
				t.Helper()
				select {
				case frame := <-ps.C:
					defer frame.Release()
					pos := bytes.Index(frame.Payload, []byte{0, 0, 1, streamID})
					if pos < 0 {
						t.Fatalf("missing PES for stream %x", streamID)
					}
					var pes mpeg2.PesPacket
					if err := pes.Decode(codec.NewBitStream(frame.Payload[pos:])); err != nil || pes.Pts != pes.Dts {
						t.Fatalf("bad PES times %d/%d: %v", pes.Pts, pes.Dts, err)
					}
					return frame.Timestamp90k, pes.Dts
				default:
					t.Fatal("no PS after synchronous publication")
					return 0, 0
				}
			}
			mux, err := media.NewProgramMuxer(media.CodecH264, media.CodecG711A)
			if err != nil {
				t.Fatal(err)
			}
			s := &screen{output: output, blank: true, lastFrame: time.Now()}
			idle := video[0]
			idle.Placeholder = true
			idle.PTS90k, idle.DTS90k = tc.last, tc.last
			if err := s.send(idle, mux); err != nil {
				t.Fatal(err)
			}
			last, lastDTS := read(0xe0)
			live := &timeline{screen: s, mux: mux, audioCodec: media.CodecG711A, rate: 8000, channels: 1}
			publish := func(u media.AccessUnit, delta int64) {
				t.Helper()
				u.PTS90k, u.DTS90k = tc.restored+delta, tc.restored+delta
				u.Discontinuity = delta == 0
				if err := live.publish(u); err != nil {
					t.Fatal(err)
				}
			}
			publish(video[0], 0)
			first, firstDTS := read(0xe0)
			if first <= last || firstDTS <= lastDTS {
				t.Fatalf("RTP %d -> %d, PES DTS %d -> %d", last, first, lastDTS, firstDTS)
			}
			if tc.restored/90 > tc.last/90 && first != uint32(tc.restored) {
				t.Fatal("already increasing PS time was shifted")
			}
			publish(media.AccessUnit{Codec: media.CodecG711A, Payload: make([]byte, 160)}, 1800)
			audio, audioDTS := read(0xc0)
			publish(video[1], 3600)
			next, nextDTS := read(0xe0)
			if audio-first != 1800 || audioDTS-firstDTS != 1800 || next-first != 3600 || nextDTS-firstDTS != 3600 {
				t.Fatal("recovery changed audio alignment or picture cadence")
			}
		})
	}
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
