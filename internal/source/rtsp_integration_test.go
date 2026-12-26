package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/media"
)

var fixtureSPS = []byte{0x67, 0x64, 0, 0x28, 0xac, 0xd9, 0x40, 0x78, 2, 0x27, 0xe5, 0x84, 0, 0, 3, 0, 4, 0, 0, 3, 0, 0xf0, 0x3c, 0x60, 0xc6, 0x58}

type rtspFixture struct {
	server    *gortsplib.Server
	stream    *gortsplib.ServerStream
	media     *description.Media
	audio     *description.Media
	format    *format.H264
	units     [][][]byte
	plays     atomic.Int32
	describes atomic.Bool
	sessions  chan *gortsplib.ServerSession
}

func (f *rtspFixture) OnDescribe(_ *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if !f.describes.Load() {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, f.stream, nil
}

func (f *rtspFixture) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if strings.HasSuffix(ctx.Request.URL.Path, "trackID=2") {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, f.stream, nil
}

func (f *rtspFixture) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	f.plays.Add(1)
	f.sessions <- ctx.Session
	encoder, err := f.format.CreateEncoder()
	if err != nil {
		return nil, err
	}
	go func() {
		for i, unit := range f.units {
			time.Sleep(30 * time.Millisecond)
			packets, err := encoder.Encode(unit)
			if err != nil {
				return
			}
			for _, packet := range packets {
				packet.Timestamp = 90000 + uint32(i)*3000
				if err := f.stream.WritePacketRTP(f.media, packet); err != nil {
					return
				}
			}
			if i == 1 {
				audio := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, Timestamp: 8000}, Payload: bytes.Repeat([]byte{0xd5}, 160)}
				if err := f.stream.WritePacketRTP(f.audio, audio); err != nil {
					return
				}
			}
		}
	}()
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func TestRTSPSourceProducesPSFromLocalH264Stream(t *testing.T) {
	url, fixture := startRTSPFixture(t)
	fanout := media.NewFanout(8)
	sub := fanout.Subscribe(context.Background())
	defer sub.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &RTSPSource{ID: "fixture", URL: url, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond, Fanout: fanout, Transport: "tcp"}
	sourceErr := make(chan error, 1)
	go func() { sourceErr <- source.Run(ctx) }()
	assertFirstKeyframePS(t, sub)
	late := fanout.Subscribe(ctx)
	defer late.Stop()
	predictive := readPSFrame(t, sub)
	if predictive.Random || !predictive.Marker || predictive.Timestamp90k != 3000 {
		t.Fatal("wrong predictive frame or timestamp")
	}
	audio := readPSFrame(t, sub)
	if audio.Marker || !bytes.Contains(audio.Payload, bytes.Repeat([]byte{0xd5}, 160)) {
		t.Fatal("missing G.711 A-law in PS")
	}
	frame := readPSFrame(t, sub)
	if !frame.Random || frame.Discontinuity || frame.Timestamp90k != 6000 || !bytes.Contains(frame.Payload, fixture.format.SPS) || !bytes.Contains(frame.Payload, fixture.format.PPS) {
		t.Fatal("late subscriber keyframe lacks parameters or correct timing")
	}
	copyFrame := readPSFrame(t, late)
	for !copyFrame.Random {
		copyFrame = readPSFrame(t, late)
	}
	if &frame.Payload[0] != &copyFrame.Payload[0] || fixture.plays.Load() != 1 {
		t.Fatal("two subscribers did not share a single pull and PS payload")
	}
	(<-fixture.sessions).Close()
	afterReconnect := assertFirstKeyframePS(t, sub)
	if afterReconnect.Timestamp90k <= frame.Timestamp90k {
		t.Fatalf("RTP timestamp reset on reconnect: before %d, after %d", frame.Timestamp90k, afterReconnect.Timestamp90k)
	}
	if videoPTS(t, afterReconnect) <= videoPTS(t, frame) {
		t.Fatal("MPEG-PS PTS reset on reconnect")
	}
	if fixture.plays.Load() != 2 {
		t.Fatal("expected exactly one reconnection after server disconnect")
	}
	cancel()
	if err := <-sourceErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("source stopped with %v, want context cancellation", err)
	}
}

func videoPTS(t *testing.T, frame media.PSFrame) uint64 {
	t.Helper()
	start := bytes.Index(frame.Payload, []byte{0, 0, 1, 0xe0})
	if start < 0 {
		t.Fatal("missing video PES")
	}
	pes := mpeg2.NewPesPacket()
	if err := pes.Decode(codec.NewBitStream(frame.Payload[start:])); err != nil {
		t.Fatal(err)
	}
	return pes.Pts
}

func TestMultipleRTSPSourcesRunIndependently(t *testing.T) {
	for _, id := range []string{"camera-a", "camera-b"} {
		id := id
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			url, _ := startRTSPFixture(t)
			fanout := media.NewFanout(8)
			sub := fanout.Subscribe(context.Background())
			defer sub.Stop()
			ctx, cancel := context.WithCancel(context.Background())
			source := &RTSPSource{ID: id, URL: url, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond, Fanout: fanout, Transport: "tcp"}
			sourceErr := make(chan error, 1)
			go func() { sourceErr <- source.Run(ctx) }()
			assertFirstKeyframePS(t, sub)
			cancel()
			if err := <-sourceErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("source stopped with %v, want context cancellation", err)
			}
		})
	}
}

func startRTSPFixture(t *testing.T, configure ...func(*testing.T, *gortsplib.Server)) (string, *rtspFixture) {
	t.Helper()
	videoFormat := &format.H264{
		PayloadTyp: 96, PacketizationMode: 1,
		SPS: fixtureSPS,
		PPS: []byte{0x68, 0xce, 0x06, 0xe2},
	}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{videoFormat}}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}}}
	unused := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.Opus{PayloadTyp: 97, ChannelCount: 2}}}
	handler := &rtspFixture{media: video, audio: audio, format: videoFormat, sessions: make(chan *gortsplib.ServerSession, 4), units: [][][]byte{
		{videoFormat.SPS, videoFormat.PPS, {0x65, 0x88, 0x84, 0, 0x33, 0xff}},
		{{0x41, 0x9a, 0x21, 0x6c, 0x45, 0xff}},
		{{0x65, 0x88, 0x84, 0, 0x33, 0xff}},
	}}
	handler.describes.Store(true)
	handler.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: handler}
	for _, setup := range configure {
		setup(t, handler.server)
	}
	if err := handler.server.Start(); err != nil {
		t.Fatal(err)
	}
	desc := &description.Session{Medias: []*description.Media{video, audio, unused}}
	handler.stream = &gortsplib.ServerStream{Server: handler.server, Desc: desc}
	if err := handler.stream.Initialize(); err != nil {
		handler.server.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		handler.stream.Close()
		handler.server.Close()
	})
	port := handler.server.NetListener().Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("rtsp://127.0.0.1:%d/stream", port), handler
}

func readPSFrame(t *testing.T, sub media.Subscriber) media.PSFrame {
	t.Helper()
	select {
	case frame, ok := <-sub.C:
		if !ok {
			t.Fatal("unexpectedly closed PS stream")
		}
		t.Cleanup(frame.Release)
		return frame
	case <-time.After(3 * time.Second):
		t.Fatal("RTSP source did not publish a PS frame")
		return media.PSFrame{}
	}
}

func assertFirstKeyframePS(t *testing.T, sub media.Subscriber) media.PSFrame {
	t.Helper()
	frame := readPSFrame(t, sub)
	if len(frame.Payload) < 4 || string(frame.Payload[:4]) != "\x00\x00\x01\xba" {
		t.Fatalf("expected PS pack header, got %x", frame.Payload[:min(8, len(frame.Payload))])
	}
	if !frame.Random || !frame.Discontinuity {
		t.Fatalf("first PS video frame should be keyframe and discontinuity: %+v", frame)
	}
	return frame
}
