package rtspout

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestReplaceBeforeCommitReleasesStagedListenerOnError(t *testing.T) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(testPort(t)))
	server, err := Start(t.Context(), addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	first := Route{Config: config.RTSPOutput{Path: "first", Username: "viewer", Password: "local-test-pass"}, Input: media.NewFanout(8)}
	second := Route{Config: config.RTSPOutput{Path: "second", Username: "viewer", Password: "local-test-pass"}, Input: media.NewFanout(8)}
	commitErr := errors.New("configuration preflight failed")
	if err := server.ReplaceBeforeCommit([]Route{first}, func() error {
		if server.route(first.Config.Path) != nil {
			t.Error("route published before commit")
		}
		return commitErr
	}); !errors.Is(err, commitErr) {
		t.Fatalf("replace returned %v, want callback error", err)
	}
	if server.server != nil || server.route(first.Config.Path) != nil {
		t.Fatal("failed callback left a staged listener or route published")
	}
	// Binding the same address proves the staged listener was closed.
	if err := server.Replace([]Route{first}); err != nil {
		t.Fatalf("second attempt could not bind released address: %v", err)
	}
	current := server.route(first.Config.Path)
	if current == nil {
		t.Fatal("first route was not published after successful retry")
	}
	if err := server.ReplaceBeforeCommit([]Route{second}, func() error { return commitErr }); !errors.Is(err, commitErr) {
		t.Fatalf("replace on an existing listener returned %v", err)
	}
	if server.route(first.Config.Path) != current || server.route(second.Config.Path) != nil {
		t.Fatal("failed callback changed the existing routes")
	}
}

func TestAuthenticatedPathsShareUnitsAndStartAtKeyframe(t *testing.T) {
	port := testPort(t)
	first, second := media.NewFanout(32), media.NewFanout(32)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server, err := Start(ctx, "127.0.0.1:"+strconv.Itoa(port), []Route{
		{Config: config.RTSPOutput{Path: "/live/first", Username: "viewer", Password: "correct"}, Input: first},
		{Config: config.RTSPOutput{Path: "/live/second", Username: "viewer", Password: "other"}, Input: second},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go publishTestUnits(ctx, first, second)

	client, packets := readClient(t, port, "/live/first", "viewer", "correct")
	defer client.Close()
	select {
	case <-packets:
	case <-time.After(4 * time.Second):
		t.Fatal("authorized viewer received no RTP packets")
	}
	if first.PSActive() || !first.UnitsActive() {
		t.Fatal("RTSP reader used the wrong fanout branch")
	}

	wrong, err := newClient(port)
	if err != nil {
		t.Fatal(err)
	}
	if err := wrong.Start(); err != nil {
		t.Fatal(err)
	}
	_, _, err = wrong.Describe(testURL(port, "/live/first", "viewer", "bad"))
	wrong.Close()
	if err == nil {
		t.Fatal("wrong password was accepted")
	}

	secondClient, secondPackets := readClient(t, port, "/live/second", "viewer", "other")
	defer secondClient.Close()
	select {
	case <-secondPackets:
	case <-time.After(4 * time.Second):
		t.Fatal("second authenticated path received no RTP packets")
	}
}

func describeWithoutSetup(t *testing.T) (*Server, Route, *gortsplib.Client, *description.Session) {
	t.Helper()
	port := testPort(t)
	input := media.NewLimitedFanout(media.Limits{QueueSize: 8, MaxSessions: 1})
	input.SetAudioFormat(media.CodecG711A, 8000, 1)
	route := Route{Config: config.RTSPOutput{Path: "/live", Username: "viewer", Password: "correct"}, Input: input}
	server, err := Start(t.Context(), "127.0.0.1:"+strconv.Itoa(port), []Route{route})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	client, err := newClient(port)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	go primeDescription(t.Context(), input)
	url := testURL(port, "/live", "viewer", "correct")
	desc, _, err := client.Describe(url)
	if err != nil {
		t.Fatal(err)
	}
	if !input.UnitsActive() {
		t.Fatal("DESCRIBE did not prime the input for SETUP")
	}
	// Keeping an authenticated control connection open must not hold
	// the sole subscription beyond the path's idle grace period.
	if _, err = client.Options(url); err != nil {
		t.Fatal(err)
	}
	return server, route, client, desc
}

func primeDescription(ctx context.Context, input *media.Fanout) {
	select {
	case <-input.Changes():
		input.PublishUnit(readerVideo(media.CodecH264, 0, true))
	case <-ctx.Done():
	}
}

func TestDescribeOnlyReleasesDemandAndAllowsDelayedSetup(t *testing.T) {
	t.Parallel()
	server, route, client, desc := describeWithoutSetup(t)
	input := route.Input
	stream := server.route(route.Config.Path)
	stream.mu.Lock()
	done := stream.done
	stream.mu.Unlock()
	select {
	case <-done:
	case <-time.After(idleGrace + 2*time.Second):
		t.Fatal("a DESCRIBE-only client prevented the upstream worker from going idle")
	}
	if input.Active() {
		t.Fatal("the only subscription remained active after idle grace")
	}
	select {
	case <-input.Changes(): // consume the release notification before priming again
	default:
		t.Fatal("no upstream release notification")
	}
	go primeDescription(t.Context(), input)
	reader := setupDescribedReader(t, client, desc, false)
	stream.mu.Lock()
	pending := stream.pending
	stream.mu.Unlock()
	if pending != 1 || len(desc.Medias) != 2 {
		t.Fatalf("two tracks must consume one session, got %d tracks and %d pending", len(desc.Medias), pending)
	}
	reader.play(t, input)
	for i := range 4 {
		u := readerVideo(media.CodecH264, int64(i+1), i == 0)
		input.PublishUnit(u)
		reader.expect(t, u)
	}
	audio := media.AccessUnit{Codec: media.CodecG711A, PTS90k: 14400, Payload: []byte{0x7f}}
	input.PublishUnit(audio)
	reader.expect(t, audio)
}

func TestDescribeOnlyReleasesRetiredRoute(t *testing.T) {
	server, route, client, desc := describeWithoutSetup(t)
	old := server.route(route.Config.Path)
	route.Config.Password = "replacement"
	if err := server.Replace([]Route{route}); err != nil {
		t.Fatal(err)
	}
	old.mu.Lock()
	pending := old.pending
	old.mu.Unlock()
	if pending != 0 || route.Input.Active() {
		t.Fatalf("retired route held by DESCRIBE, pending=%d active=%t", pending, route.Input.Active())
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err == nil || route.Input.Active() {
		t.Fatal("stale credentials reached the replacement route")
	}
}

func TestReplaceInputKeepsViewerSessionUntilReplacementKeyframe(t *testing.T) {
	port := testPort(t)
	first := media.NewFanout(32)
	second := media.NewLimitedFanout(media.Limits{QueueSize: 32, MaxSessions: 1})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	config := config.RTSPOutput{Path: "/live/switch", Username: "viewer", Password: "correct"}
	server, err := Start(ctx, "127.0.0.1:"+strconv.Itoa(port), []Route{{Config: config, Input: first}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		var index int64
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				first.PublishUnit(media.AccessUnit{
					Codec: media.CodecH264, Random: true, PTS90k: index * 3600, DTS90k: index * 3600, Received: now,
					NALUs: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, 0x88}},
				})
				index++
			}
		}
	}()

	client, err := newClient(port)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	baseURL := testURL(port, config.Path, config.Username, config.Password)
	desc, _, err := client.Describe(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	packets := make(chan *rtp.Packet, 32)
	client.OnPacketRTPAny(func(_ *description.Media, _ format.Format, pkt *rtp.Packet) {
		if pkt.Marker {
			packets <- pkt.Clone()
		}
	})
	if _, err := client.Play(nil); err != nil {
		t.Fatal(err)
	}
	readPacket := func() *rtp.Packet {
		t.Helper()
		select {
		case pkt := <-packets:
			return pkt
		case <-time.After(2 * time.Second):
			t.Fatal("viewer stopped receiving video")
			return nil
		}
	}
	last := readPacket()
	updatedConfig := config
	updatedConfig.Filter = "mask"
	if err := server.Replace([]Route{{Config: updatedConfig, Input: second}}); err != nil {
		t.Fatal(err)
	}
	waitFanoutActive(t, second)
	second.PublishUnit(media.AccessUnit{
		Codec: media.CodecH264, PTS90k: -3600, DTS90k: -3600, Received: time.Now(),
		NALUs: [][]byte{{0x41, 0x98}},
	})
	quiet := time.NewTimer(80 * time.Millisecond)
	defer quiet.Stop()
waiting:
	for {
		select {
		case pkt := <-packets:
			if pkt.Payload[len(pkt.Payload)-1] != 0x88 {
				t.Fatal("dependent frame was sent before replacement IDR")
			}
			last = pkt // the receiver may have buffered an old frame already sent
		case <-quiet.C:
			break waiting
		}
	}
	second.PublishUnit(media.AccessUnit{
		Codec: media.CodecH264, Random: true, Received: time.Now(),
		NALUs: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, 0x99}},
	})
	key := readPacket()
	if key.Payload[len(key.Payload)-1] != 0x99 || key.SSRC != last.SSRC || int16(key.SequenceNumber-last.SequenceNumber) <= 0 {
		t.Fatal("replacement keyframe did not continue the active RTP session")
	}
	if gap := int32(key.Timestamp - last.Timestamp); gap <= 0 || gap > 90000 {
		t.Fatalf("replacement source timestamp jumped by %d ticks", gap)
	}
	for _, unit := range []media.AccessUnit{
		{Codec: media.CodecH264, PTS90k: 10800, DTS90k: 3600, NALUs: [][]byte{{0x41, 0xa0}}},
		{Codec: media.CodecH264, PTS90k: 7200, DTS90k: 7200, NALUs: [][]byte{{0x01, 0xb0}}},
	} {
		second.PublishUnit(unit)
		if got := int32(readPacket().Timestamp - key.Timestamp); int64(got) != unit.PTS90k {
			t.Fatalf("reordered picture has timestamp delta %d, want %d", got, unit.PTS90k)
		}
	}
	if first.UnitsActive() {
		t.Fatal("old RTSP source subscription remained active")
	}
	if err := server.Replace(nil); err != nil {
		t.Fatal(err)
	}
	if probe, ok := second.ReserveUnits(ctx); !ok {
		t.Fatal("replacement source session remained reserved after removing its RTSP route")
	} else {
		probe.Stop()
	}
}

func TestReplaceInputDropsOldViewerWhenReplacementIsFull(t *testing.T) {
	port := testPort(t)
	first := media.NewFanout(32)
	second := media.NewLimitedFanout(media.Limits{QueueSize: 32, MaxSessions: 1})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	settings := config.RTSPOutput{Path: "/live/switch", Username: "viewer", Password: "correct"}
	server, err := Start(ctx, "127.0.0.1:"+strconv.Itoa(port), []Route{{Config: settings, Input: first}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go publishTestUnits(ctx, first, second)
	reserved, ok := second.Reserve(ctx)
	if !ok {
		t.Fatal("could not simulate a full replacement branch")
	}
	defer reserved.Stop()
	old, packets := readClient(t, port, settings.Path, settings.Username, settings.Password)
	defer old.Close()
	select {
	case <-packets:
	case <-time.After(2 * time.Second):
		t.Fatal("viewer did not start on the previous branch")
	}
	oldRoute := server.route(settings.Path)
	settings.Filter = "mask"
	if err := server.Replace([]Route{{Config: settings, Input: second}}); err != nil {
		t.Fatal(err)
	}
	if newRoute := server.route(settings.Path); newRoute == oldRoute || newRoute.currentInput() != second || first.UnitsActive() {
		t.Fatal("replacement capacity did not retire the previous branch and its route")
	}
	if _, err := oldRoute.ensure(); err != errRouteRetired {
		t.Fatalf("an in-flight request could restart the retired route: %v", err)
	}
	closed := make(chan struct{})
	go func() { _ = old.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("viewer was kept on the retired stream")
	}
	blocked, err := newClient(port)
	if err != nil {
		t.Fatal(err)
	}
	if err := blocked.Start(); err != nil {
		t.Fatal(err)
	}
	_, response, err := blocked.Describe(testURL(port, settings.Path, settings.Username, settings.Password))
	blocked.Close()
	if err == nil || response == nil || response.StatusCode != base.StatusServiceUnavailable {
		t.Fatalf("full replacement should return 503, got %v, %v", response, err)
	}
	reserved.Stop()
	viewer, updatedPackets := readClient(t, port, settings.Path, settings.Username, settings.Password)
	defer viewer.Close()
	select {
	case <-updatedPackets:
		if !second.UnitsActive() || first.UnitsActive() {
			t.Fatal("reconnected viewer did not use the replacement branch")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("viewer could not reconnect to the replacement branch after capacity was released")
	}
}

func waitFanoutActive(t *testing.T, fanout *media.Fanout) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !fanout.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !fanout.UnitsActive() {
		t.Fatal("RTSP source subscription did not become active")
	}
}

func publishTestUnits(ctx context.Context, fans ...*media.Fanout) {
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	var index uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, fanout := range fans {
				if !fanout.UnitsActive() {
					continue
				}
				unit := media.AccessUnit{Codec: media.CodecH264, PTS90k: int64(index * 3600), DTS90k: int64(index * 3600), Received: time.Now()}
				if index%25 == 0 {
					unit.Random = true
					unit.NALUs = [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, 0x88}}
				} else {
					unit.NALUs = [][]byte{{0x41, byte(index)}}
				}
				fanout.PublishUnit(unit)
			}
			index++
		}
	}
}

func readClient(t *testing.T, port int, path, user, password string) (*gortsplib.Client, <-chan struct{}) {
	t.Helper()
	client, err := newClient(port)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	baseURL := testURL(port, path, user, password)
	desc, _, err := client.Describe(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	seen := make(chan struct{})
	var once atomic.Bool
	client.OnPacketRTPAny(func(_ *description.Media, _ format.Format, _ *rtp.Packet) {
		if once.CompareAndSwap(false, true) {
			close(seen)
		}
	})
	if _, err := client.Play(nil); err != nil {
		t.Fatal(err)
	}
	return client, seen
}

func newClient(port int) (*gortsplib.Client, error) {
	protocol := gortsplib.ProtocolTCP
	return &gortsplib.Client{Scheme: "rtsp", Host: "127.0.0.1:" + strconv.Itoa(port), Protocol: &protocol, ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second}, nil
}

func testURL(port int, path, user, password string) *base.URL {
	u, err := base.ParseURL("rtsp://" + urlUser(user, password) + "@127.0.0.1:" + strconv.Itoa(port) + path)
	if err != nil {
		panic(err)
	}
	return u
}

func urlUser(user, password string) string {
	u := url.URL{User: url.UserPassword(user, password)}
	return u.User.String()
}

func testPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}
