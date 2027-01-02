package source

import (
	"bytes"
	"context"
	"net"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type switchingRTSPCamera struct {
	*rtspFixture
	playing     chan net.Conn
	closed      chan struct{}
	playPending atomic.Bool
}

func (c *switchingRTSPCamera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	c.plays.Add(1)
	c.playPending.Store(true)
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *switchingRTSPCamera) OnResponse(conn *gortsplib.ServerConn, _ *base.Response) {
	if c.playPending.Swap(false) {
		// The fixture does not send via ServerStream, so RTP-Info is absent.
		// The send is bounded so an unexpected reconnect cannot hang cleanup.
		select {
		case c.playing <- conn.NetConn():
		default:
		}
	}
}

func (c *switchingRTSPCamera) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {
	select {
	case c.closed <- struct{}{}:
	default:
	}
}

// The stream helpers overwrite SSRC. Send the two interleaved tracks with
// independent SSRCs and clocks directly over the negotiated TCP connection.
func writeInterleavedRTP(t *testing.T, conn net.Conn, channel int, packet *rtp.Packet) {
	t.Helper()
	payload, err := packet.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := (base.InterleavedFrame{Channel: channel, Payload: payload}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
}

func TestRTSPSwitchVideoSSRCWithContinuousAudio(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("local FFmpeg required for decoded pixel verification")
	}
	units := movingFixtureVideo(t, ffmpeg, "160x96")
	camera := &switchingRTSPCamera{playing: make(chan net.Conn, 1), closed: make(chan struct{}, 1)}
	url, _ := startRTSPFixture(t, func(_ *testing.T, server *gortsplib.Server) {
		camera.rtspFixture = server.Handler.(*rtspFixture)
		server.Handler = camera
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := &RTSPSource{URL: url, Transport: "tcp", Fanout: media.NewFanout(32), ReadTimeout: 2 * time.Second,
		OnDemand: true, IdleTimeout: 20 * time.Millisecond}
	first, second := source.Fanout.Subscribe(ctx), source.Fanout.Subscribe(ctx)
	defer first.Stop()
	defer second.Stop()
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("source exited with %v", err)
		}
	})
	var conn net.Conn
	select {
	case conn = <-camera.playing:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for PLAY")
	}
	encoder, err := camera.format.CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	writeVideo := func(index int, ssrc, timestamp uint32) {
		packets, err := encoder.Encode(units[index])
		if err != nil {
			t.Fatal(err)
		}
		for _, packet := range packets {
			packet.SSRC, packet.Timestamp = ssrc, timestamp
			if ssrc == 2 {
				packet.SequenceNumber += 12000
			}
			writeInterleavedRTP(t, conn, 0, packet)
		}
	}
	const switchAudioAt = 9
	writeAudio := func(index int) {
		ssrc, timestamp := uint32(3), 7000+uint32(index)*320
		if index >= switchAudioAt {
			ssrc, timestamp = 4, 30_000_000+uint32(index-switchAudioAt)*320
		}
		packet := &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 8, SSRC: ssrc, SequenceNumber: uint16(index), Timestamp: timestamp},
			Payload: bytes.Repeat([]byte{0xd5}, 160),
		}
		if index >= switchAudioAt {
			packet.SequenceNumber += 420
		}
		writeInterleavedRTP(t, conn, 2, packet)
	}
	readShared := func() media.PSFrame {
		t.Helper()
		a, b := readPSFrame(t, first), readPSFrame(t, second)
		if &a.Payload[0] != &b.Payload[0] {
			t.Fatal("subscriptions did not share PS payload")
		}
		return a
	}
	var recoveredVideo bytes.Buffer
	var lastVideo, lastAudio uint32
	var maxGap, maxAV int64
	for index := range 12 {
		if index != 0 {
			time.Sleep(30 * time.Millisecond)
		}
		if index == 5 {
			// This new sender's predictive picture must be discarded. Its
			// first IDR arrives one frame later on a different RTP time base.
			writeVideo(11, 2, 1_000_000_000)
			time.Sleep(30 * time.Millisecond)
		}
		if index < 5 {
			writeVideo(index, 1, 90_000+uint32(index)*3000)
		} else {
			writeVideo(index+7, 2, 1_000_003_000+uint32(index-5)*3000)
		}
		frame := readShared()
		boundary := index == 0 || index == 5
		if !frame.Marker || frame.Random != boundary || frame.Discontinuity != boundary || frame.Timestamp90k != frame.DecodeTime90k {
			t.Fatalf("frame %d: incorrect video type, recovery point or DTS", index)
		}
		if index > 0 && (frame.Timestamp90k <= lastVideo || frame.Timestamp90k-lastVideo > 12000) {
			t.Fatalf("frame %d: unexpected video time step %d → %d", index, lastVideo, frame.Timestamp90k)
		}
		maxGap = max(maxGap, int64(frame.Timestamp90k-lastVideo))
		lastVideo = frame.Timestamp90k
		if index >= 5 {
			recoveredVideo.Write(frame.Payload)
		}
		writeAudio(index)
		frame = readShared()
		audioStep := frame.Timestamp90k - lastAudio
		if frame.Marker || index > 0 && index != switchAudioAt && audioStep != 3600 || index == switchAudioAt && (audioStep == 0 || audioStep > 9000) {
			t.Fatalf("frame %d: audio timing changed %d → %d", index, lastAudio, frame.Timestamp90k)
		}
		lastAudio = frame.Timestamp90k
		delta := int64(lastVideo) - int64(lastAudio)
		maxAV = max(maxAV, delta, -delta)
		if delta < -9000 || delta > 9000 {
			t.Fatalf("frame %d: audio/video difference %d ticks", index, delta)
		}
	}
	if camera.plays.Load() != 1 || source.Snapshot().Retries != 0 {
		t.Fatal("in-band SSRC change opened another RTSP session")
	}
	if lost := source.Snapshot().LostPackets; lost != 0 {
		t.Fatalf("new SSRC sequence origins counted as %d missing packets", lost)
	}
	checkMovingPS(t, ffmpeg, recoveredVideo.Bytes(), 160*96, 7)
	t.Logf("7 changing decoded pictures after SSRC change; largest video PTS step %.1f ms, largest A/V skew %.1f ms", float64(maxGap)/90, float64(maxAV)/90)
	first.Stop()
	second.Stop()
	select {
	case <-camera.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("RTSP session remained open after both subscriptions stopped")
	}
	if source.Fanout.Active() {
		t.Fatal("fanout retained a subscription after stopping both outputs")
	}
}
