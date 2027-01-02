package rtspout

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestPrivateRouteSeparatesReadersAndRetiresOnRebind(t *testing.T) {
	port := testPort(t)
	input := media.NewFanout(1)
	created := make(chan *media.Fanout, 4)
	var active atomic.Int32
	input.SetViewerFactory("g711u", func(ctx context.Context) (*media.Fanout, func(), error) {
		if active.Add(1) > 2 {
			active.Add(-1)
			return nil, nil, errors.New("no slots")
		}
		out := media.NewLimitedFanout(media.Limits{QueueSize: 16, MaxSessions: 1})
		out.SetAudioFormat(media.CodecG711U, 8000, 1)
		created <- out
		return out, func() {
			if ctx.Err() == nil || out.Active() {
				t.Error("released a still active reader")
			}
			active.Add(-1)
		}, nil
	})
	endpoint := config.RTSPOutput{Path: "/live", Username: "viewer", Password: "correct"}
	route := Route{Config: endpoint, Input: input}
	server, err := Start(t.Context(), "127.0.0.1:"+strconv.Itoa(port), []Route{route})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	a := setupReader(t, port, false)
	b := setupReader(t, port, true)
	if active.Load() != 0 || input.Active() || len(created) != 0 {
		t.Fatal("DESCRIBE/SETUP reserved a private stream")
	}
	play := func(reader *testReader) *media.Fanout {
		t.Helper()
		if _, err := reader.client.Play(nil); err != nil {
			t.Fatal(err)
		}
		select {
		case output := <-created:
			waitFanoutActive(t, output)
			return output
		case <-time.After(time.Second):
			t.Fatal("PLAY did not start a private stream")
			return nil
		}
	}
	first, second := play(a), play(b)
	third := setupReader(t, port, false)
	var unavailable liberrors.ErrClientBadStatusCode
	if _, err := third.client.Play(nil); !errors.As(err, &unavailable) || unavailable.Code != base.StatusServiceUnavailable {
		t.Fatalf("over-limit PLAY should return 503, got %v", err)
	}
	if err := server.Replace([]Route{route}); err != nil {
		t.Fatal(err)
	}
	audio := media.AccessUnit{Codec: media.CodecG711U, Payload: bytes.Repeat([]byte{0x7a}, 160), PTS90k: 1800}
	partial := readerVideo(media.CodecH264, 0, true)
	partial.NALUs = partial.NALUs[1:]
	first.PublishUnit(partial)
	first.PublishUnit(audio)
	first.PublishUnit(readerVideo(media.CodecH264, 0, false))
	idr := readerVideo(media.CodecH264, 0, true)
	first.PublishUnit(idr)
	a.expect(t, idr)
	first.PublishUnit(audio)
	select {
	case pkt := <-a.packets:
		if pkt.PayloadType != 0 || pkt.Timestamp != 160 || !bytes.Equal(pkt.Payload, audio.Payload) {
			t.Fatal("private PCMU payload, timestamp or payload type changed")
		}
	case <-time.After(time.Second):
		t.Fatal("missing private PCMU packet")
	}
	other := readerVideo(media.CodecH264, 3, true)
	second.PublishUnit(other)
	b.expect(t, other)
	second.PublishUnit(audio)
	next := readerVideo(media.CodecH264, 1, false)
	first.PublishUnit(next)
	a.expect(t, next)
	if _, err := a.client.Pause(); err != nil {
		t.Fatal(err)
	}
	if active.Load() != 1 || first.Active() || !second.Active() {
		t.Fatal("PAUSE did not release only its own slot")
	}
	restarted := play(a)
	restarted.PublishUnit(idr)
	// No receipt times in the fixture. The continuity clock adds its minimum
	// 1 ms gap to the last delivered picture on the same RTSP session.
	resumed := idr
	resumed.PTS90k = next.PTS90k + 90
	a.expect(t, resumed)
	more := readerVideo(media.CodecH264, 4, false)
	second.PublishUnit(more)
	b.expect(t, more)
	previous := server.route(endpoint.Path)
	shared := media.NewFanout(8)
	if err := server.Replace([]Route{{Input: shared, Config: endpoint}}); err != nil {
		t.Fatal(err)
	}
	if active.Load() != 0 || second.Active() || restarted.Active() || server.route(endpoint.Path) == previous {
		t.Fatal("rebinding to a shared input retained private readers")
	}
	if _, err := previous.ensure(); !errors.Is(err, errRouteRetired) {
		t.Fatal("old private route remained reachable")
	}
	if err := server.Replace([]Route{route}); err != nil {
		t.Fatal(err)
	}
	replacement := setupReader(t, port, false)
	out := play(replacement)
	out.PublishUnit(idr)
	replacement.expect(t, idr)
	server.Close()
	if active.Load() != 0 || out.Active() {
		t.Fatal("server shutdown retained a private reader")
	}
}

func TestPrivateRouteReleasesFailedSubscription(t *testing.T) {
	port := testPort(t)
	input := media.NewFanout(1)
	busy := media.NewLimitedFanout(media.Limits{QueueSize: 1, MaxSessions: 1})
	blocker, ok := busy.Reserve(t.Context())
	if !ok {
		t.Fatal("reserve fixture slot")
	}
	defer blocker.Stop()
	var releases atomic.Int32
	input.SetViewerFactory("mute", func(context.Context) (*media.Fanout, func(), error) {
		return busy, func() { releases.Add(1) }, nil
	})
	server, err := Start(t.Context(), "127.0.0.1:"+strconv.Itoa(port), []Route{{
		Config: config.RTSPOutput{Path: "/live", Username: "viewer", Password: "correct"}, Input: input,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	client := setupReader(t, port, false)
	var unavailable liberrors.ErrClientBadStatusCode
	if _, err := client.client.Play(nil); !errors.As(err, &unavailable) || unavailable.Code != base.StatusServiceUnavailable {
		t.Fatalf("failed subscription should return 503, got %v", err)
	}
	if releases.Load() != 1 || busy.Active() {
		t.Fatal("unavailable subscription leaked the private permit")
	}
}
