//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

// The two SIP dialogs share one signaling socket and one media destination,
// as a platform multiplexing independent viewers by SSRC would do.
type privateGBCall struct {
	assetTestPlatform
	id           string
	ssrc         uint32
	acked        time.Time
	sequence     uint16
	program      bytes.Buffer
	video, audio []gbSceneStamp
}

func (c *privateGBCall) message(method sip.RequestMethod, seq uint32) *sip.Request {
	req := c.request(method, seq)
	req.ReplaceHeader(sip.NewHeader("Call-ID", c.id))
	return req
}

func (c *privateGBCall) invite(receiver *net.UDPConn, code int) {
	c.t.Helper()
	req := c.message(sip.INVITE, 1)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=%010d\r\n", receiver.LocalAddr().(*net.UDPAddr).Port, c.ssrc)))
	c.send(req)
	c.expectResponse(100, sip.INVITE)
	reply := c.expectResponse(code, sip.INVITE)
	c.tag, _ = reply.To().Params.Get("tag")
	if code >= 300 {
		ack := c.message(sip.ACK, 1)
		ack.ReplaceHeader(req.GetHeader("Via"))
		c.send(ack)
	}
}

func (c *privateGBCall) expectResponse(code int, method sip.RequestMethod) *sip.Response {
	c.t.Helper()
	for {
		reply, ok := c.read().(*sip.Response)
		if !ok || reply.CallID() == nil || reply.CSeq() == nil {
			c.t.Fatal("missing SIP response identity")
		}
		if reply.StatusCode == 200 && reply.CSeq().MethodName == sip.INVITE && string(*reply.CallID()) != c.id {
			// A previous 2xx can be retransmitted while the next viewer waits
			// for its first picture before ACKing its own dialog.
			continue
		}
		if string(*reply.CallID()) != c.id || reply.StatusCode != code || reply.CSeq().MethodName != method {
			c.t.Fatalf("unexpected SIP response %s %d, want %s %d", reply.CSeq().MethodName, reply.StatusCode, method, code)
		}
		return reply
	}
}

func (c *privateGBCall) ack() {
	c.acked = time.Now()
	c.send(c.message(sip.ACK, 1))
}

func receivePrivateGB(t *testing.T, receiver *net.UDPConn, calls ...*privateGBCall) {
	t.Helper()
	var wire [2048]byte
	n, err := receiver.Read(wire[:])
	if err != nil {
		t.Fatalf("reading private GB stream: %v", err)
	}
	var packet rtp.Packet
	if err := packet.Unmarshal(wire[:n]); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if packet.SSRC != c.ssrc {
			continue
		}
		if c.acked.IsZero() || packet.PayloadType != 96 || c.program.Len() > 0 && packet.SequenceNumber != c.sequence+1 {
			t.Fatal("unexpected RTP before ACK, payload type or sequence")
		}
		c.sequence = packet.SequenceNumber
		c.program.Write(packet.Payload)
		stamp := gbSceneStamp{pts: packet.Timestamp, at: time.Now()}
		if packet.Marker {
			c.video = append(c.video, stamp)
		} else if readGBSceneAudio(t, packet.Payload, packet.Timestamp) != nil {
			c.audio = append(c.audio, stamp)
		}
		return
	}
	t.Fatalf("RTP from unexpected dialog, SSRC %d", packet.SSRC)
}

func (c *privateGBCall) pixels(ctx context.Context, ffmpeg string) []byte {
	t := c.t
	t.Helper()
	if len(c.video) != 6 || len(c.audio) != 30 {
		t.Fatalf("%s incomplete presentation: %d pictures, %d packets", c.id, len(c.video), len(c.audio))
	}
	var maxGap time.Duration
	for i, frame := range c.video {
		if i > 0 {
			if frame.pts-c.video[i-1].pts != 9000 {
				t.Fatal("video PTS discontinuity")
			}
			maxGap = max(maxGap, frame.at.Sub(c.video[i-1].at))
		}
		if gbSceneAbs(int32(c.audio[i*5].pts-frame.pts)) > 1800 {
			t.Fatal("G.711 and video clocks diverged")
		}
	}
	for i := 1; i < len(c.audio); i++ {
		if c.audio[i].pts-c.audio[i-1].pts != 1800 {
			t.Fatal("audio PTS discontinuity")
		}
	}
	first := c.video[0].at.Sub(c.acked)
	if first > 2*time.Second || maxGap > 400*time.Millisecond {
		t.Fatalf("slow playback, first %s, gap %s", first, maxGap)
	}
	decoder := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0", "-an", "-vsync", "0", "-threads", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = bytes.NewReader(c.program.Bytes())
	pixels, err := decoder.Output()
	const frameSize = 160 * 96
	if err != nil || len(pixels) != 6*frameSize {
		t.Fatalf("decode private stream: %v, bytes=%d", err, len(pixels))
	}
	for i := 1; i < 6; i++ {
		if bytes.Equal(pixels[(i-1)*frameSize:i*frameSize], pixels[i*frameSize:(i+1)*frameSize]) {
			t.Fatal("frozen decoded picture")
		}
	}
	t.Logf("%s: 6 moving pictures, 30 PCMA packets, first %s, max gap %s", c.id, first, maxGap)
	return pixels
}

func TestAssetSourceViewerGB(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			testAssetSourceViewerGB(t, codec)
		})
	}
}

func testAssetSourceViewerGB(t *testing.T, codec string) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	if codec == "h265" {
		if err := virtualsource.CheckHEVC(); err != nil {
			t.Skip(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	fixture := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=10:d=1.2", "-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=0.7", "-c:v", "libx264", "-threads", "1", "-g", "12", "-bf", "2", "-c:a", "aac", filepath.Join(root, "private.mp4"))
	if out, err := fixture.CombinedOutput(); err != nil {
		t.Fatalf("create test media: %v (%s)", err, out)
	}
	platform := assetTestPlatform{t: t, udp: virtualUDP(t), sipAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}}
	cfg := config.Config{LogLevel: "error", SIP: config.SIPConfig{ListenAddress: platform.sipAddr.String(), RTPListenIP: "127.0.0.1"}, Sources: []config.Source{{
		ID: "local", MaxSessions: 2,
		VirtualSource: &config.VirtualSource{File: "private.mp4", Clock: "viewer", VideoCodec: codec, Width: 160, Height: 96, FPS: 10, Audio: "g711a", EndAction: "stop", DurationMS: 600},
		Targets:       []config.Platform{{ID: "gb", Server: platform.udp.LocalAddr().String(), ServerID: "server", Domain: "test", DeviceID: "asset-device", ChannelID: "asset-video", Username: "fixture", Password: "fixture-only"}},
	}}}.WithDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(&cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- gateway.runManager(cancel) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	platform.register()
	source := gateway.inputs["local"].virtual
	receiver := virtualUDP(t)
	call := func(id int) *privateGBCall {
		return &privateGBCall{assetTestPlatform: platform, id: fmt.Sprintf("viewer-%d", id), ssrc: uint32(100000010 + id)}
	}
	first, second, overflow := call(1), call(2), call(3)
	first.invite(receiver, 200)
	second.invite(receiver, 200)
	overflow.invite(receiver, 503)
	first.send(first.message(sip.ACK, 2))
	if err := receiver.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var buf [2048]byte
	if _, err := receiver.Read(buf[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("media before correct ACK: %v", err)
	}
	if p := source.Snapshot().VirtualProgram; p.ReservedViewers != 2 || p.Viewers != 0 || p.EncoderStarts != 0 {
		t.Fatalf("bad viewer reservation: %+v", p)
	}
	if err := receiver.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	first.ack()
	for len(first.video) < 2 {
		receivePrivateGB(t, receiver, first)
	}
	second.ack()
	for len(first.audio) < 30 || len(first.video) < 6 || len(second.audio) < 30 || len(second.video) < 6 {
		receivePrivateGB(t, receiver, first, second)
	}
	waitIdle := func(starts uint64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			p := source.Snapshot().VirtualProgram
			if p.ReservedViewers == 0 && p.Viewers == 0 && p.EncoderStarts == starts {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("private slots not reclaimed after playback: %+v", p)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitIdle(2)
	replay := call(4)
	replay.invite(receiver, 200)
	replay.ack()
	for len(replay.audio) < 30 || len(replay.video) < 6 {
		receivePrivateGB(t, receiver, replay)
	}
	waitIdle(3)
	expected := first.pixels(ctx, ffmpeg)
	for _, other := range []*privateGBCall{second, replay} {
		if !bytes.Equal(other.pixels(ctx, ffmpeg), expected) {
			t.Fatal("viewer did not restart at the same first picture")
		}
	}
	stopped := call(5)
	stopped.invite(receiver, 200)
	stopped.ack()
	for len(stopped.video) < 1 {
		receivePrivateGB(t, receiver, stopped)
	}
	stopped.send(stopped.message(sip.BYE, 2))
	stopped.expectResponse(200, sip.BYE)
	waitIdle(4)
	cancel()
	platform.register()
}
