package media

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestFanoutFlushWaitsForDerivedPublication(t *testing.T) {
	input, output := NewFanout(4), NewFanout(4)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ps := output.Subscribe(ctx)
	defer ps.Stop()
	units, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe to derived units")
	}
	defer units.Stop()
	var canceled atomic.Int32
	generation := input.Generation()
	unlink, ok := input.LinkGeneration(generation, output, func() { canceled.Add(1) })
	if !ok || !input.AcquireGeneration(generation) {
		t.Fatal("cannot pin the live input")
	}
	done := make(chan struct{})
	go func() {
		input.Flush()
		close(done)
	}()
	// A pending writer blocks further readers. Wait for the actual lock
	// contention instead of inferring callback order from a short sleep.
	for input.generationMu.TryRLock() {
		input.generationMu.RUnlock()
		if ctx.Err() != nil {
			input.ReleaseGeneration()
			t.Fatal("flush did not reach the pinned generation")
		}
		runtime.Gosched()
	}
	if input.Generation() != generation || canceled.Load() != 0 {
		input.ReleaseGeneration()
		t.Fatal("flush invalidated an in-progress memory publication")
	}
	_ = output.Publish(PSFrame{Payload: []byte{1}})
	held := <-ps.C
	defer held.Release()
	_ = output.Publish(PSFrame{Payload: []byte{2}})
	_ = output.PublishUnit(AccessUnit{Codec: CodecH264, Random: true})
	input.ReleaseGeneration()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("flush did not finish")
	}
	unlink()
	if canceled.Load() != 1 || !ps.Superseded(held) || len(ps.C) != 0 || len(units.C) != 0 {
		t.Fatal("old encoder, checked-out frame or queued output survived flush")
	}
	if input.AcquireGeneration(generation) {
		input.ReleaseGeneration()
		t.Fatal("old generation accepted another commit")
	}
	if _, ok := input.LinkGeneration(generation, output, cancel); ok {
		t.Fatal("linked encoder from an obsolete keyframe")
	}
	_ = output.Publish(PSFrame{Payload: []byte{3}, Random: true})
	next := <-ps.C
	defer next.Release()
	if ps.Superseded(next) || !next.RecoveryRequired || !next.Discontinuity {
		t.Fatal("new output did not announce the recovery boundary")
	}
}

func TestFanoutUnlinkJoinsPropagationBeforeNextProgram(t *testing.T) {
	input, output := NewFanout(4), NewFanout(4)
	sub := output.Subscribe(t.Context())
	defer sub.Stop()
	entered, resume := make(chan struct{}), make(chan struct{})
	unlink, ok := input.LinkGeneration(input.Generation(), output, func() {
		close(entered)
		<-resume
	})
	if !ok {
		t.Fatal("cannot link encoder")
	}
	flushed := make(chan struct{})
	go func() { input.Flush(); close(flushed) }()
	<-entered
	// Neither fanout lock may be held through a derived callback. In
	// particular the new program may start while the old one detaches.
	var canceled atomic.Bool
	other, ok := input.LinkGeneration(input.Generation(), output, func() { canceled.Store(true) })
	if !ok {
		close(resume)
		t.Fatal("cannot link the next input generation")
	}
	ready := make(chan struct{})
	published := make(chan struct{})
	go func() {
		close(ready)
		unlink()
		_ = output.Publish(PSFrame{Payload: []byte{42}})
		close(published)
	}()
	<-ready
	close(resume)
	<-published
	<-flushed
	unlink()
	other()
	input.Flush()
	if canceled.Load() || output.Generation() != 1 || len(sub.C) != 1 || input.derived != nil {
		t.Fatal("late invalidation cleared the replacement program or retained a detached callback")
	}
}
