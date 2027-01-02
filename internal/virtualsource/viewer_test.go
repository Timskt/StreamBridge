//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestVirtualSourceViewerStartsAtFirstPictureAndReclaimsSlots(t *testing.T) {
	ff, assets, scratch := liveTestEnvironment(t, true)
	liveVideoFixture(t, ff, assets)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=10:d=1.2",
		"-c:v", "libx264", "-g", "10", "-bf", "0", "-threads", "1", filepath.Join(assets, "copy.mp4"))
	for _, mode := range []string{"encode", "copy"} {
		t.Run(mode, func(t *testing.T) {
			spec := config.VirtualSource{File: "live.mp4", Clock: "viewer", VideoMode: mode, Width: 160, Height: 96, FPS: 10}
			if mode == "copy" {
				spec.File = "copy.mp4"
			}
			rootCtx, stop := context.WithCancel(t.Context())
			defer stop()
			shared := media.NewFanout(8)
			s := New(config.Source{ID: "private", VirtualSource: &spec, QueueSize: 32}, 1, shared, nil)
			done := make(chan error, 1)
			go func() { done <- s.Run(rootCtx) }()
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			sharedSub, ok := shared.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("shared channel reservation")
			}
			defer sharedSub.Stop()
			firstCtx, cancelFirst := context.WithCancel(ctx)
			defer cancelFirst()
			var viewers [2]media.Subscriber
			var release [2]func()
			for i, sessionCtx := range []context.Context{firstCtx, ctx} {
				out, closeViewer, err := s.NewViewer(sessionCtx)
				if err != nil {
					t.Fatal(err)
				}
				release[i] = closeViewer
				defer closeViewer()
				viewers[i], ok = out.ReserveUnits(sessionCtx)
				if !ok {
					t.Fatal("could not reserve private stream")
				}
				defer viewers[i].Stop()
				if _, ok := out.Reserve(sessionCtx); ok {
					t.Fatal("a second reader entered the same private timeline")
				}
			}
			if _, _, err := s.NewViewer(ctx); !errors.Is(err, ErrViewerCapacity) {
				t.Fatal("third viewer should be rejected", err)
			}
			time.Sleep(80 * time.Millisecond)
			reserved := s.Snapshot().VirtualProgram
			if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 || reserved.Viewers != 0 || reserved.ReservedViewers != 2 || reserved.EncoderStarts != 0 || reserved.CopyStarts != 0 {
				t.Fatalf("pre-PLAY reservation touched an asset: %+v %v", reserved, err)
			}
			var pictures [2]bytes.Buffer
			var count [2]int
			var previous [2]time.Time
			var maxGap time.Duration
			read := func(i int) {
				t.Helper()
				u := nextProgramVideo(t, ctx, viewers[i])
				if u.PTS90k != int64(count[i])*9000 || u.DTS90k != u.PTS90k || u.Discontinuity != (count[i] == 0) {
					t.Fatalf("viewer %d picture %d, PTS %d, discontinuity %t", i, count[i], u.PTS90k, u.Discontinuity)
				}
				if count[i] == 0 {
					if !u.Random || len(u.NALUs) < 3 || u.NALUs[0][0]&31 != 7 || u.NALUs[1][0]&31 != 8 {
						t.Fatalf("viewer %d started without decoder configuration", i)
					}
				} else {
					maxGap = max(maxGap, u.Received.Sub(previous[i]))
				}
				previous[i] = u.Received
				pictures[i].Write(u.AnnexB())
				count[i]++
			}
			viewers[0].Start()
			for range 4 {
				read(0)
			}
			viewers[1].Start()
			for range 5 {
				read(1)
				read(0)
			}
			observed := s.Snapshot()
			p := observed.VirtualProgram
			if observed.State != "streaming" || observed.PTS90k != 0 || p.Clock != "viewer" || p.Viewers != 2 || p.ReservedViewers != 0 || p.ItemIndex != 0 || p.EncoderPID != 0 || p.EncoderStarts+p.CopyStarts != 2 {
				t.Fatalf("private state is missing or claims a shared clock: %+v %+v", observed, p)
			}
			if _, err := s.Command(ProgramCommand{Action: "restart"}); !errors.Is(err, ErrProgramUnavailable) {
				t.Fatal("unexpected global control on a private timeline", err)
			}
			cancelFirst() // automatic release, even if the owner never calls release
			waitForViewers(t, s, 1, 0)
			release[0]()
			read(1)
			_, closePending, err := s.NewViewer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer closePending()
			waitForViewers(t, s, 1, 1)
			stop() // neither the second PLAY nor the pending transport has ended
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("parent cancellation did not reclaim both private workers")
			}
			waitForViewers(t, s, 0, 0)
			waitForLiveCleanup(t, s, scratch)
			if _, _, err := s.NewViewer(ctx); !errors.Is(err, context.Canceled) {
				t.Fatal("closed channel still admits viewers", err)
			}
			if len(sharedSub.C) != 0 || len(workers) != 0 || s.Snapshot().VideoFrames < uint64(count[0]+count[1]) || maxGap > 350*time.Millisecond {
				t.Fatalf("private sessions leaked frames, lost metrics or stalled, max gap %s", maxGap)
			}
			first := decodeProgram(t, ff, &pictures[0], 160, 96, count[0])
			second := decodeProgram(t, ff, &pictures[1], 160, 96, count[1])
			for i, luma := range second {
				if !bytes.Equal(luma, first[i]) || i != 0 && bytes.Equal(luma, second[i-1]) {
					t.Fatalf("wrong starting point or frozen picture %d", i)
				}
			}
			t.Logf("staggered private viewers, %d/%d decoded frames, maximum interval %s; cancel and parent shutdown reclaimed both slots", count[0], count[1], maxGap)
		})
	}
}

func waitForViewers(t *testing.T, source *Source, active, reserved int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p := source.Snapshot().VirtualProgram
		if p.Viewers == active && p.ReservedViewers == reserved && len(workers) == active+reserved {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("wanted %d active, %d reserved, observed %+v with %d permits", active, reserved, source.Snapshot().VirtualProgram, len(workers))
}

func TestVirtualSourceViewerMaxSessionsAndPendingCancellation(t *testing.T) {
	s := New(config.Source{MaxSessions: 1, VirtualSource: &config.VirtualSource{File: "pending.mp4", Clock: "viewer"}}, 1, media.NewFanout(4), nil)
	defer s.viewers.close()
	for range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		_, release, err := s.NewViewer(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if _, _, err := s.NewViewer(ctx); !errors.Is(err, ErrViewerCapacity) {
			cancel()
			t.Fatal("source limit ignored", err)
		}
		cancel()
		release()
		release()
		waitForViewers(t, s, 0, 0)
		if _, _, err := s.NewViewer(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("admitted canceled transport", err)
		}
	}
	if p := s.Snapshot().VirtualProgram; p.EncoderStarts != 0 || p.CopyStarts != 0 || s.Snapshot().Retries != 0 {
		t.Fatal("reservation unexpectedly consumed media")
	}
}
