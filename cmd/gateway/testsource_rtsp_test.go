package main

import (
	"hash/fnv"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"streambridge/internal/app"
)

func TestVirtualRTSPSourceDrillFlagsByEdition(t *testing.T) {
	for _, args := range [][]string{{"--rtsp-fault", "2:audio-loss"}, {"--rtsp-duration", "1s"}} {
		// In Standard each flag is recognized, but the plan is incomplete.
		err := runTestSource(args)
		if err == nil || strings.Contains(err.Error(), "flag provided but not defined") != app.Lite {
			t.Fatalf("unexpected %s availability (lite=%t): %v", args[0], app.Lite, err)
		}
	}
}

func TestParseVirtualH264FixtureIsBoundedAndContainsMotionFrames(t *testing.T) {
	frames, sps, pps, err := parseVirtualH264Fixture(virtualSourceFixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(virtualSourceFixture) > virtualRTSPMaxFixtureBytes {
		t.Fatalf("fixture is too large: %d bytes", len(virtualSourceFixture))
	}
	if len(frames) < 20 || len(sps) == 0 || len(pps) == 0 {
		t.Fatalf("fixture has frames=%d, SPS=%d bytes, PPS=%d bytes", len(frames), len(sps), len(pps))
	}
	var unique uint64
	for index, frame := range frames {
		if accessUnitSize(frame) > virtualRTSPMaxFrameBytes {
			t.Fatalf("frame %d exceeds access-unit limit", index)
		}
		for _, nalu := range frame {
			for _, value := range nalu {
				unique = unique*1099511628211 ^ uint64(value)
			}
		}
	}
	if unique == 0 {
		t.Fatal("fixture NAL data did not vary")
	}
}

func TestVirtualRTSPSourceRequiresLoopback(t *testing.T) {
	if _, err := startVirtualRTSPSource("0.0.0.0:0", "test-token-123"); err == nil {
		t.Fatal("expected non-loopback RTSP bind to fail")
	}
}

func TestVirtualRTSPSourceBearerAndChangingH264Media(t *testing.T) {
	source, err := startVirtualRTSPSource("127.0.0.1:0", "test-token-123")
	if err != nil {
		t.Fatal(err)
	}
	address := source.Addr()
	streamURL := "rtsp://" + address + "/" + virtualRTSPPath

	unauthorized := newVirtualTestRTSPClient(t, streamURL, "")
	if err := unauthorized.Start(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := unauthorized.Describe(parseVirtualTestURL(t, streamURL)); err == nil {
		t.Fatal("unauthenticated DESCRIBE succeeded")
	}
	unauthorized.Close()

	client := newVirtualTestRTSPClient(t, streamURL, "test-token-123")
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	description, _, err := client.Describe(parseVirtualTestURL(t, streamURL))
	if err != nil {
		client.Close()
		source.Close()
		t.Fatal(err)
	}
	var h264Format *format.H264
	media := description.FindFormat(&h264Format)
	if len(description.Medias) != 1 || media == nil || h264Format == nil || len(h264Format.SPS) == 0 || len(h264Format.PPS) == 0 {
		client.Close()
		source.Close()
		t.Fatal("default DESCRIBE must only advertise H.264 with SPS/PPS")
	}
	if err := client.SetupAll(description.BaseURL, description.Medias); err != nil {
		client.Close()
		source.Close()
		t.Fatal(err)
	}
	type packetSample struct {
		timestamp uint32
		payload   uint64
	}
	packets := make(chan packetSample, 512)
	client.OnPacketRTP(media, h264Format, func(packet *rtp.Packet) {
		hash := fnv.New64a()
		_, _ = hash.Write(packet.Payload)
		select {
		case packets <- packetSample{timestamp: packet.Timestamp, payload: hash.Sum64()}:
		default:
		}
	})
	if _, err := client.Play(nil); err != nil {
		client.Close()
		source.Close()
		t.Fatal(err)
	}
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	frameHashes := make(map[uint32]uint64)
	for len(frameHashes) < 7 {
		select {
		case packet := <-packets:
			frameHashes[packet.timestamp] = frameHashes[packet.timestamp]*1099511628211 ^ packet.payload
		case <-deadline.C:
			client.Close()
			source.Close()
			t.Fatalf("received only %d distinct RTP timestamps", len(frameHashes))
		}
	}
	uniqueFrames := make(map[uint64]struct{})
	for _, hash := range frameHashes {
		uniqueFrames[hash] = struct{}{}
	}
	if len(uniqueFrames) < 3 {
		client.Close()
		source.Close()
		t.Fatalf("received %d RTP timestamps but only %d distinct frame payloads", len(frameHashes), len(uniqueFrames))
	}
	source.mu.Lock()
	seenMethods := make(map[string]bool, len(source.requests))
	for _, method := range source.requests {
		seenMethods[method] = true
	}
	source.mu.Unlock()
	for _, method := range []string{"OPTIONS", "DESCRIBE", "SETUP", "PLAY"} {
		if !seenMethods[method] {
			client.Close()
			source.Close()
			t.Fatalf("RTSP client did not exercise %s, methods=%v", method, seenMethods)
		}
	}
	client.Close()
	waitVirtualRTSPSessions(t, source, 0)
	source.Close()
	select {
	case <-source.done:
	default:
		t.Fatal("virtual RTSP publisher did not stop")
	}
	if conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("RTSP listener remained open after cancellation")
	}
}

func TestVirtualRTSPSourceDigestCredentials(t *testing.T) {
	source, err := startVirtualRTSPSource("127.0.0.1:0", "test-token-123")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	streamURL := "rtsp://" + virtualRTSPUsername + ":test-token-123@" + source.Addr() + "/" + virtualRTSPPath
	client := newVirtualTestRTSPClient(t, streamURL, "")
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	description, _, err := client.Describe(parseVirtualTestURL(t, streamURL))
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetupAll(description.BaseURL, description.Medias); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Play(nil); err != nil {
		t.Fatal(err)
	}
}

func TestVirtualRTSPSourceLimitsClients(t *testing.T) {
	source, err := startVirtualRTSPSource("127.0.0.1:0", "test-token-123")
	if err != nil {
		t.Fatal(err)
	}
	streamURL := "rtsp://" + source.Addr() + "/" + virtualRTSPPath
	clients := make([]*gortsplib.Client, 0, virtualRTSPMaxClients)
	defer func() {
		for _, client := range clients {
			client.Close()
		}
		source.Close()
	}()
	var descriptionURL *base.URL
	var medias []*description.Media
	for index := 0; index < virtualRTSPMaxClients; index++ {
		client := newVirtualTestRTSPClient(t, streamURL, "test-token-123")
		if err := client.Start(); err != nil {
			t.Fatal(err)
		}
		description, _, err := client.Describe(parseVirtualTestURL(t, streamURL))
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			descriptionURL = description.BaseURL
			medias = description.Medias
		}
		if err := client.SetupAll(description.BaseURL, description.Medias); err != nil {
			t.Fatal(err)
		}
		clients = append(clients, client)
	}
	extra := newVirtualTestRTSPClient(t, streamURL, "test-token-123")
	if err := extra.Start(); err != nil {
		t.Fatal(err)
	}
	if err := extra.SetupAll(descriptionURL, medias); err == nil {
		extra.Close()
		t.Fatal("fifth RTSP session exceeded client limit")
	}
	extra.Close()
}

func newVirtualTestRTSPClient(t *testing.T, address, token string) *gortsplib.Client {
	t.Helper()
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	protocol := gortsplib.ProtocolTCP
	client := &gortsplib.Client{Scheme: parsed.Scheme, Host: parsed.Host, Protocol: &protocol, ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second}
	if token != "" {
		client.OnRequest = func(request *base.Request) {
			if request.Header == nil {
				request.Header = make(base.Header)
			}
			request.Header["Authorization"] = base.HeaderValue{"Bearer " + token}
		}
	}
	return client
}

func parseVirtualTestURL(t *testing.T, address string) *base.URL {
	t.Helper()
	parsed, err := base.ParseURL(address)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func waitVirtualRTSPSessions(t *testing.T, source *virtualRTSPSource, count int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		source.mu.Lock()
		active := len(source.sessions)
		source.mu.Unlock()
		if active == count {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	t.Fatalf("active sessions=%d, want %d", len(source.sessions), count)
}
