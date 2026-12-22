package rtspout

import (
	"context"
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

func TestReplaceInputKeepsViewerSessionUntilReplacementKeyframe(t *testing.T) {
	port := testPort(t)
	first, second := media.NewFanout(32), media.NewFanout(32)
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
					NALUs: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, byte(index)}},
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
	var packets atomic.Uint64
	firstPacket := make(chan struct{})
	var firstOnce atomic.Bool
	client.OnPacketRTPAny(func(_ *description.Media, _ format.Format, _ *rtp.Packet) {
		packets.Add(1)
		if firstOnce.CompareAndSwap(false, true) {
			close(firstPacket)
		}
	})
	if _, err := client.Play(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstPacket:
	case <-time.After(2 * time.Second):
		t.Fatal("viewer did not receive the initial keyframe")
	}
	updatedConfig := config
	updatedConfig.Filter = "mask"
	if err := server.Replace([]Route{{Config: updatedConfig, Input: second}}); err != nil {
		t.Fatal(err)
	}
	beforeSwitch := packets.Load()
	waitFanoutActive(t, second)
	second.PublishUnit(media.AccessUnit{
		Codec: media.CodecH264, PTS90k: 180000, DTS90k: 180000, Received: time.Now(),
		NALUs: [][]byte{{0x41, 0x01}},
	})
	time.Sleep(80 * time.Millisecond)
	if packets.Load() != beforeSwitch {
		t.Fatalf("dependent frame was sent before replacement IDR: before=%d after=%d", beforeSwitch, packets.Load())
	}
	second.PublishUnit(media.AccessUnit{
		Codec: media.CodecH264, Random: true, PTS90k: 270000, DTS90k: 270000, Received: time.Now(),
		NALUs: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, 0x99}},
	})
	deadline := time.Now().Add(2 * time.Second)
	for packets.Load() == beforeSwitch && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if packets.Load() == beforeSwitch {
		t.Fatal("viewer did not receive the replacement keyframe")
	}
	if first.UnitsActive() {
		t.Fatal("old RTSP source subscription remained active")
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
