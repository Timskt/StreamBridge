//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// synctest starts at midnight on Saturday, 2000-01-01 UTC.
func scheduledMasks() config.Filter {
	return config.Filter{
		ID:     "privacy",
		Layers: []config.FilterLayer{{Type: "mask", Width: 60, Height: 96}},
		Scenes: []config.FilterScene{{
			Schedule: config.Schedule{TimeZone: "UTC", Days: []string{"sat"}, Start: "00:01", End: "00:03"},
			Layers:   []config.FilterLayer{{Type: "mask", X: 80, Width: 48, Height: 96}},
		}},
	}
}

func TestSceneWorkerTransitions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		in := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: 1})
		out := media.NewFanout(4)
		limit := NewLimiter(1)
		go RunLimited(ctx, scheduledMasks(), in, out, limit)
		viewer := out.Subscribe(ctx)
		synctest.Wait()
		if !in.UnitsActive() || in.KeyframeEpoch() != 1 {
			t.Fatal("initial source subscription missing")
		}
		// Consume the initial notification so a detach/reattach is observable.
		select {
		case <-in.Changes():
		default:
			t.Fatal("missing initial subscription notification")
		}
		out.Publish(media.PSFrame{Random: true})
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(viewer.C) != 0 || in.KeyframeEpoch() != 2 || len(in.Changes()) != 0 {
			t.Fatal("scene start must flush old output and request a fresh IDR on the same subscription")
		}

		// Inspecting the malformed SPS would put the worker in retry backoff.
		// Neither a queued pre-switch IDR nor a new P frame can start an encoder.
		in.PublishUnit(media.AccessUnit{Codec: media.CodecH264, Random: true, Received: time.Now().Add(-time.Nanosecond), NALUs: [][]byte{{7}}})
		in.PublishUnit(media.AccessUnit{Codec: media.CodecH264, Received: time.Now(), NALUs: [][]byte{{1}}})
		synctest.Wait()
		if !in.Active() || len(viewer.C) != 0 {
			t.Fatal("worker must wait for a fresh IDR")
		}
		out.Publish(media.PSFrame{Random: true})
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(viewer.C) != 1 || in.KeyframeEpoch() != 2 {
			t.Fatal("unchanged scene restarted the encoder")
		}

		// A queued template gets the next slot at the end of this scene.
		ready, release := limit.reserve()
		time.Sleep(time.Minute)
		synctest.Wait()
		select {
		case <-ready:
		default:
			t.Fatal("waiting template did not receive the encoder slot")
		}
		if in.Active() || len(viewer.C) != 0 || limit.Snapshot().Waiting != 1 {
			t.Fatal("outgoing scene retained upstream or queued video during handoff")
		}
		release()
		synctest.Wait()
		if !in.Active() || in.KeyframeEpoch() != 3 {
			t.Fatal("resume did not resubscribe for a new keyframe")
		}
		viewer.Stop()
		synctest.Wait()
		if in.Active() || limit.Snapshot() != (LimitSnapshot{Max: 1}) {
			t.Fatal("idle scene retained the source or encoder slot")
		}
	})
}

func TestScenePrivacyPixels(t *testing.T) {
	plan, err := config.CompileFilter(scheduledMasks())
	if err != nil {
		t.Fatal(err)
	}
	frames := sample(t, media.CodecH264, "160x96", 5, 0, 10)
	for _, minute := range []int{0, 1, 3} {
		spec := plan.At(time.Date(2000, 1, 1, 0, minute, 0, 0, time.UTC))
		output := applyFilter(t, spec, frames)
		if len(output) != len(frames) || !output[0].Random {
			t.Fatalf("minute %d: missing frames or initial IDR", minute)
		}
		cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-frames:v", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
		cmd.Stdin = bytes.NewReader(output[0].AnnexB())
		luma := runCommand(t, cmd)
		if len(luma) != 160*96 || luma[48*160+36] > 16 || (luma[48*160+100] < 16) != (minute == 1) {
			t.Fatalf("minute %d: wrong baseline or scheduled mask", minute)
		}
	}
}
