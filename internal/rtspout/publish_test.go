package rtspout

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtp"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

type publishReceiver struct {
	mu        sync.Mutex
	server    *gortsplib.Server
	username  string
	password  string
	events    []string
	packets   chan *rtp.Packet
	announced *description.Session
}

func (r *publishReceiver) OnAnnounce(ctx *gortsplib.ServerHandlerOnAnnounceCtx) (*base.Response, error) {
	if r.username != "" && !ctx.Conn.VerifyCredentials(ctx.Request, r.username, r.password) {
		return &base.Response{StatusCode: base.StatusUnauthorized}, liberrors.ErrServerAuth{}
	}
	r.mu.Lock()
	r.events = append(r.events, "ANNOUNCE")
	r.announced = ctx.Description
	r.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (r *publishReceiver) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	r.mu.Lock()
	r.events = append(r.events, "SETUP")
	r.mu.Unlock()
	if ctx.Session.State() == gortsplib.ServerSessionStateInitial {
		return &base.Response{StatusCode: base.StatusNotImplemented}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, nil, nil
}

func (r *publishReceiver) OnRecord(ctx *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	r.mu.Lock()
	r.events = append(r.events, "RECORD")
	r.mu.Unlock()
	ctx.Session.OnPacketRTPAny(func(_ *description.Media, _ format.Format, packet *rtp.Packet) {
		select {
		case r.packets <- packet.Clone():
		default:
		}
	})
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (r *publishReceiver) snapshot() ([]string, *description.Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...), r.announced
}

func TestPublisherUsesAnnounceSetupRecordAndSendsAccessUnits(t *testing.T) {
	input := media.NewFanout(8)
	input.SetAudioFormat("", 8000, 1)
	receiver := &publishReceiver{packets: make(chan *rtp.Packet, 32), username: "publisher", password: "correct horse"}
	receiver.server = &gortsplib.Server{
		RTSPAddress: "127.0.0.1:0", Handler: receiver,
		AuthMethods: []auth.Method{auth.MethodDigestMD5},
	}
	if err := receiver.server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(receiver.server.Close)
	port := receiver.server.NetListener().Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := newPublisher(nil, Route{
		Config: config.RTSPOutput{
			PublishURL: "rtsp://127.0.0.1:" + strconv.Itoa(port) + "/receive",
			Username:   receiver.username,
			Password:   receiver.password,
		},
		Input: input,
	})
	done := make(chan error, 1)
	go func() { done <- p.publishOnce(ctx) }()
	waitUnitsActive(t, input)
	input.PublishUnit(publishTestKeyframe(9000))

	first := receiveEndOfAccessUnit(t, receiver.packets, 9000)
	if first.SSRC == 0 || first.PayloadType != 96 {
		t.Fatalf("unexpected first published RTP packet: %+v", first.Header)
	}
	input.PublishUnit(media.AccessUnit{
		Codec: media.CodecH264, PTS90k: 12600, DTS90k: 12600,
		NALUs: [][]byte{{0x41, 0xa8, 0xb1}},
	})
	second := receiveEndOfAccessUnit(t, receiver.packets, 12600)
	if second.SSRC != first.SSRC || second.SequenceNumber != first.SequenceNumber+1 {
		t.Fatalf("RTP sequence did not continue: first=%d second=%d", first.SequenceNumber, second.SequenceNumber)
	}

	events, announced := receiver.snapshot()
	if len(events) != 3 || events[0] != "ANNOUNCE" || events[1] != "SETUP" || events[2] != "RECORD" {
		t.Fatalf("unexpected RTSP publisher methods: %v", events)
	}
	video, _ := mediaTracks(announced)
	if video == nil || video.Type != description.MediaTypeVideo {
		t.Fatalf("publisher announced no H.264 video: %+v", announced)
	}
	if _, ok := video.Formats[0].(*format.H264); !ok {
		t.Fatalf("publisher announced unexpected video format %T", video.Formats[0])
	}

	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("publishOnce after cancellation returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RTSP publisher did not stop after cancellation")
	}
	if input.UnitsActive() {
		t.Fatal("publisher left its media subscription active")
	}
}

func publishTestKeyframe(pts int64) media.AccessUnit {
	return media.AccessUnit{
		Codec: media.CodecH264, Random: true, PTS90k: pts, DTS90k: pts,
		NALUs: [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, 0x88, 0x84}},
	}
}

func waitUnitsActive(t *testing.T, input *media.Fanout) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !input.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !input.UnitsActive() {
		t.Fatal("RTSP publisher did not subscribe to the source")
	}
}

func receiveEndOfAccessUnit(t *testing.T, packets <-chan *rtp.Packet, timestamp uint32) *rtp.Packet {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case packet := <-packets:
			if packet.Timestamp == timestamp && packet.Marker {
				return packet
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for end of RTP access unit at timestamp %d", timestamp)
			return nil
		}
	}
}
