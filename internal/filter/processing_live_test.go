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
	p.started(os.Getpid(), false)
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
	processing.started(os.Getpid(), true)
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
