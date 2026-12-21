package source

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"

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

type cyclingCamera struct {
	*recoveryCamera
	connections chan *gortsplib.ServerConn
	closed      atomic.Int32
	sessions    atomic.Int32
}

func (c *cyclingCamera) OnConnOpen(ctx *gortsplib.ServerHandlerOnConnOpenCtx) {
	c.connections <- ctx.Conn
}

func (c *cyclingCamera) OnConnClose(*gortsplib.ServerHandlerOnConnCloseCtx) {
	c.closed.Add(1)
}

func (c *cyclingCamera) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx) {
	c.sessions.Add(1)
}

func (c *cyclingCamera) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {
	c.sessions.Add(-1)
}

func TestOnDemandRepeatedDisconnectAndIdle(t *testing.T) {
	camera := &cyclingCamera{
		recoveryCamera: &recoveryCamera{playing: make(chan struct{}, 1)},
		connections:    make(chan *gortsplib.ServerConn, 16),
	}
	url, _ := startRTSPFixture(t, func(_ *testing.T, server *gortsplib.Server) {
		camera.rtspFixture = server.Handler.(*rtspFixture)
		server.Handler = camera
	})
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 1})
	source := &RTSPSource{
		URL: url, Fanout: fanout, Transport: "tcp", OnDemand: true,
		IdleTimeout: 10 * time.Millisecond, MinDelay: 10 * time.Millisecond,
	}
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
		case <-time.After(2 * time.Second):
			t.Error("source failed to shut down")
		}
	}()
	for cycle := 1; cycle <= 6; cycle++ {
		sub := fanout.Subscribe(ctx)
		var last uint32
		for pass := range 2 {
			select {
			case <-camera.playing:
			case <-time.After(2 * time.Second):
				t.Fatalf("cycle %d pass %d: no RTSP PLAY", cycle, pass)
			}
			conn := <-camera.connections
			camera.video(t, uint16(2*cycle+pass), 0, camera.units[2][0])
			frame := assertFirstKeyframePS(t, sub)
			if pass == 1 && frame.Timestamp90k <= last {
				t.Fatal("reconnected stream did not resume the timeline")
			}
			last = frame.Timestamp90k
			if pass == 0 {
				conn.Close() // unplanned loss while a viewer remains
			} else {
				sub.Stop() // normal idle shutdown after recovery
			}
		}
		deadline := time.Now().Add(2 * time.Second)
		for source.Snapshot().State != "idle" || camera.closed.Load() != int32(2*cycle) || camera.sessions.Load() != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("cycle %d: state=%s closed=%d sessions=%d", cycle, source.Snapshot().State, camera.closed.Load(), camera.sessions.Load())
			}
			time.Sleep(time.Millisecond)
		}
		if source.Snapshot().Retries != uint64(cycle) || len(camera.connections) != 0 || fanout.Active() {
			t.Fatalf("cycle %d: unexpected retry, extra connection or lingering viewer", cycle)
		}
	}
}
