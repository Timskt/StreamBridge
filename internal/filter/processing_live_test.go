//go:build !lite && !liteweb

package filter

import (
	"os"
	"sync"
	"testing"
	"time"
)

func TestProcessingStartupStages(t *testing.T) {
	var p Processing
	if p.Snapshot().Startup != nil {
		t.Fatal("unused worker reported a start")
	}
	p.transition("waiting_keyframe")
	if got := p.Snapshot().Startup; got == nil || got.KeyframeMS != nil || got.TotalMS != nil {
		t.Fatal("waiting worker reported a completed stage")
	}
	p.keyframe()
	p.started(os.Getpid(), false, 0)
	if got := p.Snapshot().Startup; got.LaunchMS == nil || got.TotalMS != nil {
		t.Fatal("launch was confused with first output")
	}
	base := time.Now()
	p.waitingAt = base
	p.keyframeAt = base.Add(400 * time.Millisecond)
	p.launchedAt = base.Add(425 * time.Millisecond)
	p.published(base, base.Add(500*time.Millisecond), 0, true)
	p.published(base, base.Add(540*time.Millisecond), 0, false)
	p.stopped(false)
	p.transition("idle")
	got := p.Snapshot().Startup
	if *got.KeyframeMS != 400 || *got.LaunchMS != 25 || *got.OutputMS != 75 || *got.TotalMS != 500 || got.PeakMS != 500 {
		t.Fatal("incorrect timing after worker teardown")
	}
	p.stopped(true)
	if next := p.Snapshot().Startup; next.TotalMS != nil || next.PeakMS != 500 || next.KeyframeMS != nil || *got.TotalMS != 500 {
		t.Fatal("recovery retained stale stages or lost the peak")
	}
}

func TestProcessingSnapshotConcurrentReaders(t *testing.T) {
	processing := &Processing{}
	processing.started(os.Getpid(), true, 25)
	processing.input.Store(17)
	processing.output.Store(12)
	processing.skipped.Store(3)

	const readers = 12
	const samples = 40
	var wait sync.WaitGroup
	for range readers {
		wait.Go(func() {
			for range samples {
				status := processing.Snapshot()
				if status.PID != os.Getpid() || status.State != "encoding" || !status.Adaptive {
					t.Errorf("unexpected processing status %+v", status)
					return
				}
				if status.InputFrames != 17 || status.OutputFrames != 12 || status.SkippedFrames != 3 {
					t.Errorf("unexpected frame counters %+v", status)
					return
				}
			}
		})
	}
	wait.Wait()
}

func TestProcessingRateStartsAfterFirstPictureAndResetsOnRestart(t *testing.T) {
	var p Processing
	p.transition("waiting_keyframe")
	p.keyframe()
	p.started(os.Getpid(), false, 25)
	if got := p.Snapshot(); got.FPSLimit != 25 || got.RateSampled {
		t.Fatalf("invalid initial sample: %+v", got)
	}
	p.sample.at = time.Now().Add(-time.Second)
	if got := p.Snapshot(); got.RateSampled {
		t.Fatalf("reported a frame rate while waiting for the first picture: %+v", got)
	}
	now := time.Now()
	p.published(now, now, 0, true)
	p.sample.at = now.Add(-time.Second)
	if got := p.Snapshot(); got.RateSampled {
		t.Fatalf("included first-frame wait in the frame rate: %+v", got)
	}
	p.sample.at = time.Now().Add(-time.Second)
	p.input.Add(25)
	if got := p.Snapshot(); !got.RateSampled || got.InputFPS < 24 || got.OutputFPS != 0 {
		t.Fatalf("did not measure zero output after the first picture: %+v", got)
	}
	p.stopped(true)
	p.keyframe()
	p.started(os.Getpid(), true, 8)
	if got := p.Snapshot(); got.RateSampled || got.FPSLimit != 8 || got.InputFrames != 25 || got.OutputFrames != 1 {
		t.Fatalf("restart retained the old rate or discarded lifetime counters: %+v", got)
	}
}

func TestProcessingFirstPictureSupersedesLateStandby(t *testing.T) {
	var p Processing
	wake := make(chan struct{}, 1)
	p.WatchAppearance(wake)
	defer p.WatchAppearance(nil)
	p.started(os.Getpid(), false, 25)
	p.transition("standby") // Last black IDR while waiting for FFmpeg output.
	<-wake
	if state, visible := p.RenderState(); state != "standby" || visible {
		t.Fatal("process launch exposed a picture before publication")
	}
	now := time.Now()
	p.published(now, now, 0, true)
	if state, visible := p.RenderState(); state != "encoding" || !visible || len(wake) != 1 {
		t.Fatalf("first protected IDR failed to resume appearance monitoring: %s, visible=%t", state, visible)
	}
}

func TestProcessingFirstPictureWakesAppearanceAndStartsActivityWindow(t *testing.T) {
	var p Processing
	wake := make(chan struct{}, 1)
	p.WatchAppearance(wake)
	defer p.WatchAppearance(nil)
	p.transition("waiting_keyframe")
	p.keyframe()
	p.started(os.Getpid(), false, 0)
	<-wake // The watcher has read the current state before the first picture.
	if state, visible := p.RenderState(); state != "encoding" || visible {
		t.Fatalf("unexpected render state %s visible=%t", state, visible)
	}
	if _, fps, sampled := p.Activity(); fps != 0 || sampled {
		t.Fatalf("reported output before the first picture: %.1f", fps)
	}
	now := time.Now()
	p.published(now, now, 0, true)
	select {
	case <-wake:
	default:
		t.Fatal("no appearance notification at the first visible picture")
	}
	if _, visible := p.RenderState(); !visible || p.activityOutput != 1 || !p.activityAt.Equal(now) {
		t.Fatal("first picture did not start a new activity baseline")
	}
	for range 25 {
		p.published(now, now, 0, false)
	}
	if len(wake) != 0 {
		t.Fatal("ordinary pictures should not wake the appearance scheduler")
	}
	p.activityAt = time.Now().Add(-time.Second)
	if _, fps, sampled := p.Activity(); !sampled || fps < 24 || fps > 25 {
		t.Fatalf("activity rate includes startup wait or first picture: %.1f", fps)
	}
	p.stopped(true)
	p.started(os.Getpid(), false, 0)
	if _, fps, sampled := p.Activity(); fps != 0 || sampled {
		t.Fatalf("old rate leaked into a new worker: %.1f", fps)
	}
}
