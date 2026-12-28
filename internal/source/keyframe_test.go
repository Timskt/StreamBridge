package source

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtcp"

	"streambridge/internal/media"
)

func TestKeyframeRequestMode(t *testing.T) {
	const sdp = "v=0\r\nm=audio 0 RTP/AVP 8\r\na=rtcp-fb:* nack pli\r\n" +
		"m=video 0 RTP/AVP 96 97\r\na=rtcp-fb:97 nack pli\r\na=rtcp-fb:96 nack\r\n"
	video := &description.Media{Type: description.MediaTypeVideo}
	desc := &description.Session{Medias: []*description.Media{{Type: description.MediaTypeAudio}, video}}
	for _, tc := range []struct{ mode, attributes, want string }{
		{"", "a=rtcp-fb:* nack pli", ""},
		{"off", "a=rtcp-fb:* ccm fir", ""},
		{"auto", "", ""},
		{"auto", "a=rtcp-fb:96 ccm fir", "fir"},
		{"auto", "a=rtcp-fb:* ccm fir\r\na=rtcp-fb:96 NACK PLI", "pli"},
		{"auto", "a=rtcp-fb:* nack pli", "pli"},
		{"pli", "a=rtcp-fb:96 ccm fir", "pli"},
		{"fir", "", "fir"},
	} {
		requester := newKeyframeRequester(tc.mode, []byte(sdp+tc.attributes), desc, video, 96)
		got := ""
		if requester != nil {
			got = requester.mode
		}
		if got != tc.want {
			t.Errorf("mode %q with %q selected %q, want %q", tc.mode, tc.attributes, got, tc.want)
		}
	}
}

type keyframeCamera struct {
	*recoveryCamera
	feedback string
	requests chan rtcp.Packet
}

func (c *keyframeCamera) OnResponse(conn *gortsplib.ServerConn, res *base.Response) {
	if c.feedback != "" && len(res.Body) != 0 {
		res.Body = bytes.Replace(res.Body, []byte("m=audio"), []byte("a=rtcp-fb:"+c.feedback+"\r\nm=audio"), 1)
	}
	c.recoveryCamera.OnResponse(conn, res)
}

func (c *keyframeCamera) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	ctx.Session.OnPacketRTCP(c.media, func(packet rtcp.Packet) {
		switch packet.(type) {
		case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
			c.requests <- packet
		}
	})
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func startKeyframeCamera(t *testing.T, transport, mode, feedback string) (*keyframeCamera, *RTSPSource, media.Subscriber) {
	t.Helper()
	camera := &keyframeCamera{
		recoveryCamera: &recoveryCamera{playing: make(chan struct{}, 1)},
		feedback:       feedback,
		requests:       make(chan rtcp.Packet, 8),
	}
	url, _ := startRTSPFixture(t, func(t *testing.T, server *gortsplib.Server) {
		if transport == "udp" {
			enableFixtureUDP(t, server)
		}
		camera.rtspFixture = server.Handler.(*rtspFixture)
		server.Handler = camera
	})
	source := &RTSPSource{URL: url, Transport: transport, Fanout: media.NewFanout(8), KeyframeRequest: mode}
	ctx, cancel := context.WithCancel(t.Context())
	sub := source.Fanout.Subscribe(ctx)
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("source exited with %v", err)
		}
	})
	select {
	case <-camera.playing:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for PLAY")
	}
	return camera, source, sub
}

func (c *keyframeCamera) request(t *testing.T) rtcp.Packet {
	t.Helper()
	select {
	case packet := <-c.requests:
		return packet
	case <-time.After(3 * time.Second):
		t.Fatal("no keyframe request received")
		return nil
	}
}

func TestKeyframeRequestFirstSubscriberUDP(t *testing.T) {
	camera, _, sub := startKeyframeCamera(t, "udp", "auto", "96 nack pli")
	camera.video(t, 10, 0, camera.units[1][0])
	videoSSRC := camera.stream.Stats().Medias[camera.media].Formats[camera.format].LocalSSRC
	packet := camera.request(t)
	pli, ok := packet.(*rtcp.PictureLossIndication)
	if !ok || pli.SenderSSRC == 0 || pli.MediaSSRC != videoSSRC {
		t.Fatalf("unexpected feedback %v for video SSRC %d", packet, videoSSRC)
	}
	camera.video(t, 11, 1, camera.units[2][0])
	assertFirstKeyframePS(t, sub)
}

func TestKeyframeRequestAfterOutputCongestion(t *testing.T) {
	camera, source, sub := startKeyframeCamera(t, "tcp", "auto", "96 nack pli")
	idr, predictive := camera.units[2][0], camera.units[1][0]
	camera.video(t, 1, 0, idr)
	assertFirstKeyframePS(t, sub)
	for i := 1; i <= cap(sub.C)+1; i++ {
		camera.video(t, uint16(i+1), uint32(i), predictive)
	}
	deadline := time.After(3 * time.Second)
	for source.Fanout.Overflows() == 0 {
		select {
		case <-deadline:
			t.Fatal("subscriber queue never overflowed")
		case <-time.After(time.Millisecond):
		}
	}
	if len(camera.requests) != 0 {
		t.Fatal("requested an IDR before the output resumed")
	}
	// Source video is intact. Only the output has lost its references.
	for frame := range sub.Frames(t.Context()) {
		if !frame.RecoveryRequired || frame.Random {
			t.Fatal("missing output recovery marker")
		}
		break
	}
	index := uint32(cap(sub.C) + 2)
	camera.video(t, uint16(index+1), index, predictive)
	if _, ok := camera.request(t).(*rtcp.PictureLossIndication); !ok {
		t.Fatal("expected output recovery PLI")
	}
	camera.video(t, uint16(index+2), index+1, idr)
	if frame := readPSFrame(t, sub); frame.Random || frame.Discontinuity {
		t.Fatal("output congestion interrupted the input")
	}
	if frame := readPSFrame(t, sub); !frame.Random || !bytes.Contains(frame.Payload, camera.format.SPS) || !bytes.Contains(frame.Payload, camera.format.PPS) {
		t.Fatal("missing random access frame with parameters after PLI")
	}
}

func TestKeyframeRequestSuppressed(t *testing.T) {
	for _, tc := range []struct{ name, mode, feedback string }{
		{"default", "", "96 nack pli"},
		{"unsupported", "auto", "97 ccm fir"},
		{"no-viewers", "pli", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			camera, source, sub := startKeyframeCamera(t, "tcp", tc.mode, tc.feedback)
			if tc.name == "no-viewers" {
				sub.Stop()
			}
			camera.video(t, 10, 0, camera.units[1][0])
			camera.video(t, 12, 2, camera.units[1][0])
			camera.video(t, 13, 3, camera.units[2][0])
			deadline := time.Now().Add(3 * time.Second)
			for source.stats.state.Load() != streaming {
				if time.Now().After(deadline) {
					t.Fatal("missing input video")
				}
				time.Sleep(time.Millisecond)
			}
			select {
			case packet := <-camera.requests:
				t.Fatalf("unexpected feedback: %v", packet)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

func TestKeyframeRequestJoinAndVideoRecoveryTCP(t *testing.T) {
	t.Parallel()
	camera, source, sub := startKeyframeCamera(t, "tcp", "fir", "")
	idr, predictive := camera.units[2][0], camera.units[1][0]
	camera.video(t, 10, 0, idr)
	assertFirstKeyframePS(t, sub)
	select {
	case packet := <-camera.requests:
		t.Fatalf("first packet already contains an IDR: %v", packet)
	case <-time.After(50 * time.Millisecond):
	}
	late := source.Fanout.Subscribe(t.Context())
	defer late.Stop()
	camera.video(t, 11, 1, predictive)
	videoSSRC := camera.stream.Stats().Medias[camera.media].Formats[camera.format].LocalSSRC
	readFIR := func() *rtcp.FullIntraRequest {
		t.Helper()
		packet := camera.request(t)
		fir, ok := packet.(*rtcp.FullIntraRequest)
		if !ok || fir.SenderSSRC == 0 || fir.MediaSSRC != 0 || len(fir.FIR) != 1 || fir.FIR[0].SSRC != videoSSRC {
			t.Fatalf("unexpected feedback %v for video SSRC %d", packet, videoSSRC)
		}
		return fir
	}
	first := readFIR()
	if frame := readPSFrame(t, sub); !frame.Marker || frame.Random {
		t.Fatal("late join interrupted the current viewer")
	}
	camera.video(t, 13, 3, predictive) // jump over packet 12
	select {
	case packet := <-camera.requests:
		t.Fatalf("feedback was not rate-limited: %v", packet)
	case <-time.After(keyframeRequestInterval):
	}
	camera.video(t, 14, 4, predictive)
	second := readFIR()
	if second.SenderSSRC != first.SenderSSRC || second.FIR[0].SequenceNumber != first.FIR[0].SequenceNumber+1 {
		t.Fatal("FIR sender changed or sequence did not advance")
	}
	camera.video(t, 15, 5, idr)
	assertFirstKeyframePS(t, sub)
}

func TestKeyframeRequestCoalescing(t *testing.T) {
	r := keyframeRequester{}
	if !r.due(1, false) {
		t.Fatal("first join did not request feedback")
	}
	r.attempts = 1
	for epoch := uint64(2); epoch <= 64; epoch++ {
		if !r.due(epoch, false) || r.attempts != 1 {
			t.Fatal("late join replenished pending feedback")
		}
	}
	if !r.due(64, true) || r.attempts != 0 {
		t.Fatal("video loss did not initiate recovery")
	}
	r.attempts = 2
	if !r.due(64, true) || r.attempts != 2 {
		t.Fatal("repeated gaps reset the recovery budget")
	}
	r.pending = false
	r.attempts = maxKeyframeAttempts
	if r.due(64, true) {
		t.Fatal("loss extended an exhausted recovery")
	}
	r.recovered()
	if r.due(64, false) || !r.due(64, true) || r.attempts != 0 {
		t.Fatal("new gap after recovery did not start a new round")
	}
}

func TestKeyframeWriteFailureBudget(t *testing.T) {
	s := &RTSPSource{Fanout: media.NewFanout(1)}
	r := keyframeRequester{pending: true}
	for range maxKeyframeAttempts {
		r.recordAttempt(s, context.Canceled)
	}
	stats := s.Snapshot()
	if r.pending || stats.KeyframeRequests != 0 || stats.KeyframeRetries != 2 || stats.KeyframeWriteErrors != 3 || stats.KeyframeFullRounds != 1 {
		t.Fatalf("failed RTCP writes did not consume the bounded budget: %+v", stats)
	}
}

func TestKeyframeFeedbackLossAndRecovery(t *testing.T) {
	for _, mode := range []string{"pli", "fir"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			camera, source, sub := startKeyframeCamera(t, "tcp", mode, "")
			predictive, idr := camera.units[1][0], camera.units[2][0]
			camera.video(t, 10, 0, predictive)
			first := camera.request(t)
			for i := 1; i < maxKeyframeAttempts; i++ {
				late, ok := source.Fanout.SubscribeUnits(t.Context())
				if !ok {
					t.Fatal("late viewer rejected")
				}
				defer late.Stop()
				time.Sleep(keyframeRequestInterval + 30*time.Millisecond)
				camera.video(t, uint16(10+i), uint32(i), predictive)
				feedback := camera.request(t)
				if mode == "fir" && feedback.(*rtcp.FullIntraRequest).FIR[0] != first.(*rtcp.FullIntraRequest).FIR[0] {
					t.Fatal("FIR retry changed command")
				}
				if mode == "pli" && feedback.(*rtcp.PictureLossIndication).MediaSSRC != first.(*rtcp.PictureLossIndication).MediaSSRC {
					t.Fatal("PLI retry changed source")
				}
			}
			time.Sleep(keyframeRequestInterval + 30*time.Millisecond)
			camera.video(t, 13, 3, predictive)
			select {
			case <-camera.requests:
				t.Fatal("exceeded retry budget")
			case <-time.After(100 * time.Millisecond):
			}
			source.Fanout.RequestKeyframe()
			camera.video(t, 14, 4, predictive)
			camera.request(t)
			camera.video(t, 15, 5, idr)
			assertFirstKeyframePS(t, sub)
			time.Sleep(keyframeRequestInterval + 30*time.Millisecond)
			camera.video(t, 16, 6, predictive)
			if frame := readPSFrame(t, sub); frame.Random || !frame.Marker {
				t.Fatal("missing predicted frame after recovery")
			}
			stats := source.Snapshot()
			if stats.KeyframeRequests != 4 || stats.KeyframeRetries != 2 || stats.KeyframeFullRounds != 1 || stats.KeyframeWriteErrors != 0 {
				t.Fatalf("unexpected RTCP feedback counters: %+v", stats)
			}
			select {
			case <-camera.requests:
				t.Fatal("feedback continued after recovery")
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
}
