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
	go func() { done <- p.input.Publish(ctx, p.openSession) }()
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
	video := newTarget(nil, announced.Medias).video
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
			t.Fatalf("publisher after cancellation returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RTSP publisher did not stop after cancellation")
	}
	if input.UnitsActive() {
		t.Fatal("publisher left its media subscription active")
	}
}

func TestRTSPPublisherRebindKeepsSessionUntilTracksChange(t *testing.T) {
	receiver := &publishReceiver{packets: make(chan *rtp.Packet, 32)}
	receiver.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: receiver}
	if err := receiver.server.Start(); err != nil {
		t.Fatal(err)
	}
	defer receiver.server.Close()
	endpoint := "rtsp://" + receiver.server.NetListener().Addr().String() + "/receive"
	first, masked, audio := media.NewFanout(16), media.NewFanout(16), media.NewFanout(16)
	audio.SetAudioFormat(media.CodecG711U, 8000, 1)
	route := Route{Config: config.RTSPOutput{PublishURL: endpoint}, Input: first}
	server, err := Start(t.Context(), "", []Route{route})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	waitUnitsActive(t, first)
	first.PublishUnit(publishTestKeyframe(90000))
	last := receiveEndOfAccessUnit(t, receiver.packets, 90000)
	route.Config.Filter, route.Input = "masked", masked
	if err := server.Replace([]Route{route}); err != nil {
		t.Fatal(err)
	}
	waitUnitsActive(t, masked)
	if first.Active() {
		t.Fatal("old RTSP publishing subscription survived replacement")
	}
	first.PublishUnit(publishTestKeyframe(95000))
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 1}}})
	partial := publishTestKeyframe(1000)
	partial.NALUs = partial.NALUs[2:]
	masked.PublishUnit(partial)
	key := publishTestKeyframe(0)
	key.NALUs[2][2] = 0xee
	masked.PublishUnit(key)
	for {
		select {
		case packet := <-receiver.packets:
			if packet.SSRC != last.SSRC || packet.SequenceNumber != last.SequenceNumber+1 || packet.Timestamp != 90090 {
				t.Fatalf("stale media, broken clock or publisher restart: %+v", packet.Header)
			}
			last = packet
		case <-time.After(2 * time.Second):
			t.Fatal("replacement did not publish its keyframe")
		}
		if last.Marker {
			break
		}
	}
	if last.Payload[len(last.Payload)-1] != 0xee {
		t.Fatal("replacement did not start with its own complete IDR")
	}
	for _, pts := range []int64{10800, 7200} {
		masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 2}}, PTS90k: pts, DTS90k: 3600})
		packet := receiveEndOfAccessUnit(t, receiver.packets, 90090+uint32(pts))
		if packet.SSRC != last.SSRC || packet.SequenceNumber != last.SequenceNumber+1 {
			t.Fatal("RTP sequence did not continue after a B-frame")
		}
		last = packet
	}
	if events, _ := receiver.snapshot(); len(events) != 3 {
		t.Fatalf("compatible replacement renegotiated: %v", events)
	}
	route.Input = audio
	if err := server.Replace([]Route{route}); err != nil {
		t.Fatal(err)
	}
	waitUnitsActive(t, audio)
	audio.PublishUnit(publishTestKeyframe(0))
	receiveEndOfAccessUnit(t, receiver.packets, 100980)
	if events, desc := receiver.snapshot(); len(events) != 7 || len(desc.Medias) != 2 {
		t.Fatalf("track change did not re-ANNOUNCE both tracks: %v", events)
	}
	server.Close()
	if masked.Active() || audio.Active() {
		t.Fatal("RTSP publishing subscriptions leaked")
	}
}

func TestPullAndPublishPauseIndependently(t *testing.T) {
	receiver := &publishReceiver{packets: make(chan *rtp.Packet, 32)}
	receiver.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: receiver}
	if err := receiver.server.Start(); err != nil {
		t.Fatal(err)
	}
	defer receiver.server.Close()
	push := Route{Config: config.RTSPOutput{PublishURL: "rtsp://" + receiver.server.NetListener().Addr().String() + "/receive"}, Input: media.NewFanout(16)}
	pull := Route{Config: config.RTSPOutput{Path: "/live", Username: "viewer", Password: "correct"}, Input: media.NewFanout(16)}
	port := testPort(t)
	address := "127.0.0.1:" + strconv.Itoa(port)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	server, err := Start(ctx, address, []Route{pull, push})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	view := func(index int64) *testReader {
		t.Helper()
		go func() {
			// The previous viewer's departure can still be pending here.
			for !pull.Input.UnitsActive() {
				select {
				case <-pull.Input.Changes():
				case <-ctx.Done():
					return
				}
			}
			pull.Input.PublishUnit(readerVideo(media.CodecH264, index-1, true))
		}()
		reader := setupReader(t, port, true)
		reader.play(t, pull.Input)
		first := readerVideo(media.CodecH264, index, true)
		pull.Input.PublishUnit(first)
		reader.expect(t, first)
		return reader
	}
	firstReader := view(1)
	waitUnitsActive(t, push.Input)
	push.Input.PublishUnit(publishTestKeyframe(9000))
	first := receiveEndOfAccessUnit(t, receiver.packets, 9000)
	if err := server.Replace([]Route{push}); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- firstReader.client.Wait() }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("paused RTSP path kept its viewer")
	}
	if pull.Input.Active() {
		t.Fatal("paused RTSP path kept its media subscription")
	}
	push.Input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, PTS90k: 12600, DTS90k: 12600, NALUs: [][]byte{{0x41, 0x42}}})
	second := receiveEndOfAccessUnit(t, receiver.packets, 12600)
	if first.SSRC != second.SSRC || second.SequenceNumber != first.SequenceNumber+1 || second.Payload[len(second.Payload)-1] != 0x42 {
		t.Fatal("pausing the pull path interrupted the ongoing publisher")
	}
	if err := server.Replace([]Route{pull, push}); err != nil {
		t.Fatal(err)
	}
	reader := view(2)
	if err := server.Replace([]Route{pull}); err != nil {
		t.Fatal(err)
	}
	if push.Input.Active() || !pull.Input.Active() {
		t.Fatal("pausing the publisher leaked or removed the wrong subscription")
	}
	playing := readerVideo(media.CodecH264, 3, false)
	pull.Input.PublishUnit(playing)
	reader.expect(t, playing)
	if err := server.Replace([]Route{pull, push}); err != nil {
		t.Fatal(err)
	}
	waitUnitsActive(t, push.Input)
	push.Input.PublishUnit(publishTestKeyframe(18000))
	receiveEndOfAccessUnit(t, receiver.packets, 18000)
	if events, _ := receiver.snapshot(); len(events) != 6 {
		t.Fatalf("expected exactly two RTSP publish negotiations, got %v", events)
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
