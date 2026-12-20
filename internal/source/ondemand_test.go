package source

import (
	"context"
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestOnDemandSharesOnePullUntilIdle(t *testing.T) {
	url, fixture := startRTSPFixture(t)
	fanout := media.NewFanout(16)
	source := &RTSPSource{URL: url, Fanout: fanout, Transport: "tcp", OnDemand: true, IdleTimeout: 100 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Errorf("shutdown: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("source did not shut down")
		}
	}()
	pending, _ := fanout.Reserve(ctx)
	select {
	case <-fixture.sessions:
		t.Fatal("RTSP started without an active subscriber")
	case <-time.After(40 * time.Millisecond):
	}
	pending.Start()
	other := fanout.Subscribe(ctx)
	assertFirstKeyframePS(t, pending)
	assertFirstKeyframePS(t, other)
	pending.Stop()
	time.Sleep(2 * source.IdleTimeout)
	if source.Snapshot().State != "streaming" {
		t.Fatal("source stopped while second subscriber was active")
	}
	other.Stop()
	time.Sleep(20 * time.Millisecond)
	reopened := fanout.Subscribe(ctx)
	time.Sleep(2 * source.IdleTimeout)
	if fixture.plays.Load() != 1 || source.Snapshot().State != "streaming" {
		t.Fatal("rapid reopen did not reuse existing connection")
	}
	reopened.Stop()
	deadline := time.Now().Add(2 * time.Second)
	for source.Snapshot().State != "idle" {
		if time.Now().After(deadline) {
			t.Fatal("source stayed connected after idle timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
	last := fanout.Subscribe(ctx)
	defer last.Stop()
	assertFirstKeyframePS(t, last)
	if fixture.plays.Load() != 2 || source.Snapshot().Retries != 0 {
		t.Fatal("expected exactly one new PLAY, without a reconnect retry")
	}
}
