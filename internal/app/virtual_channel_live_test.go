//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/rtspout"
)

func TestVirtualOnlyGBDecodesCroppedRTPAndRecords(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
	defer cancel()
	sample, err := exec.CommandContext(ctx, ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=10", "-frames:v", "10", "-c:v", "libx264", "-preset", "ultrafast", "-threads", "1", "-g", "10", "-bf", "0", "-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Fatalf("generate H.264: %v", err)
	}
	var frames []h264.AnnexB
	for len(sample) > 0 {
		n := bytes.Index(sample[4:], []byte{0, 0, 0, 1, 9})
		if n < 0 {
			n = len(sample)
		} else {
			n += 4
		}
		var au h264.AnnexB
		if err := au.Unmarshal(sample[:n]); err != nil {
			t.Fatal(err)
		}
		frames = append(frames, au[1:])
		sample = sample[n:]
	}
	if len(frames) != 10 {
		t.Fatalf("generated %d frames", len(frames))
	}
	camera := media.NewFanout(16)
	cameraAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	upstream, err := rtspout.Start(ctx, cameraAddr, []rtspout.Route{{Config: config.RTSPOutput{Path: "/camera", Username: "fixture", Password: "fixture-only"}, Input: camera}})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for n := int64(0); ; n++ {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				camera.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: frames[n%10], Random: n%10 == 0, PTS90k: 9000 * n, DTS90k: 9000 * n, Received: now})
			}
		}
	}()
	defer func() { cancel(); <-feedDone }()
	platform := virtualUDP(t)
	receiver := virtualUDP(t)
	sipAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}
	root := t.TempDir()
	cfg := config.Config{
		SIP:      config.SIPConfig{ListenAddress: sipAddr.String(), RTPListenIP: "127.0.0.1"},
		LogLevel: "error", FilterMaxWorkers: 1,
		Sources: []config.Source{{ID: "camera", URL: "rtsp://fixture:fixture-only@" + cameraAddr + "/camera", RTSPTransport: "tcp",
			VirtualChannels: []config.VirtualChannel{{ID: "crop", ChannelID: "cropped-video", X: 80, Y: 40, Width: 160, Height: 100, OutputWidth: 80, OutputHeight: 50,
				Recording: config.RecordingConfig{Directory: root, PreEventSeconds: 1, PostEventSeconds: 1, RingMaxMiB: 1, MaxMiB: 2, MaxFiles: 4},
				Targets:   []config.Platform{{ID: "gb", Server: platform.LocalAddr().String(), ServerID: "server", Domain: "test", DeviceID: "crop-device", Username: "fixture", Password: "fixture-only"}},
			}},
		}},
	}.WithDefaults()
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
		case <-time.After(3 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	read := func() sip.Message {
		t.Helper()
		if err := platform.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 8192)
		n, peer, err := platform.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		if peer.String() != sipAddr.String() {
			t.Fatal("SIP used an unexpected socket")
		}
		msg, err := sip.ParseMessage(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	send := func(msg sip.Message) {
		t.Helper()
		if _, err := platform.WriteToUDP([]byte(msg.String()), sipAddr); err != nil {
			t.Fatal(err)
		}
	}
	reg, ok := read().(*sip.Request)
	if !ok || reg.Method != sip.REGISTER || reg.From().Address.User != "crop-device" {
		t.Fatal("missing virtual registration")
	}
	send(sip.NewResponseFromRequest(reg, 200, "OK", nil))
	request := func(method sip.RequestMethod, seq uint32, tag string) *sip.Request {
		req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: "crop-device", Host: "127.0.0.1", Port: sipAddr.Port})
		req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP "+platform.LocalAddr().String()+";branch="+sip.GenerateBranch()+";rport"))
		req.AppendHeader(sip.NewHeader("From", "<sip:server@test>;tag=remote"))
		to := "<sip:cropped-video@test>"
		if tag != "" {
			to += ";tag=" + tag
		}
		req.AppendHeader(sip.NewHeader("To", to))
		req.AppendHeader(sip.NewHeader("Call-ID", "virtual-wire"))
		req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
		req.SetBody(nil)
		return req
	}
	invite := request(sip.INVITE, 1, "")
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
	send(invite)
	response, ok := read().(*sip.Response)
	if !ok || response.StatusCode != 100 {
		t.Fatal("missing INVITE 100")
	}
	response, ok = read().(*sip.Response)
	if !ok || response.StatusCode != 200 {
		t.Fatal("missing INVITE 200")
	}
	tag, _ := response.To().Params.Get("tag")
	send(request(sip.ACK, 1, tag))
	if err := gateway.TriggerRecording("camera"); err == nil {
		t.Fatal("virtual recorder was reachable through original source")
	}
	if !gateway.RecordingStatus()["camera#crop"].EventEnabled {
		t.Fatal("missing virtual recording status")
	}
	var ps bytes.Buffer
	var previous uint32
	data := make([]byte, 2048)
	if err := receiver.SetReadDeadline(time.Now().Add(7 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for i := 0; i < 8; {
		n, err := receiver.Read(data)
		if err != nil {
			t.Fatal(err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(data[:n]); err != nil {
			t.Fatal(err)
		}
		if packet.SSRC != 100000011 || packet.PayloadType != 96 {
			t.Fatal("bad virtual RTP identity")
		}
		ps.Write(packet.Payload)
		if packet.Marker {
			stamp := packet.Timestamp
			if i > 0 && (int32(stamp-previous) <= 0 || time.Since(last) > 2*time.Second) {
				t.Fatal("virtual pictures have a time discontinuity")
			}
			if i == 1 {
				if err := gateway.TriggerRecording("camera#crop"); err != nil {
					t.Fatal(err)
				}
			}
			previous, last, i = stamp, time.Now(), i+1
		}
	}
	in := gateway.inputs["camera"]
	before := in.virtuals["crop"]
	if !before.output.PSActive() || !before.output.UnitsActive() || in.source.Fanout.PSActive() {
		t.Fatal("GB and recorder did not share the crop branch")
	}
	send(request(sip.BYE, 2, tag))
	response, ok = read().(*sip.Response)
	if !ok || response.StatusCode != 200 || before.output.PSActive() {
		t.Fatal("BYE did not release virtual GB media")
	}
	verifyVirtualPixels(t, ctx, ff, ps.Bytes(), 8)
	dir := filepath.Join(root, "camera#crop")
	deadline := time.Now().Add(4 * time.Second)
	for gateway.RecordingStatus()["camera#crop"].EventFiles == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.ps"))
	if err != nil || len(files) != 1 {
		t.Fatalf("virtual event did not finalize: count=%d, %v", len(files), err)
	}
	recorded, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	verifyVirtualPixels(t, ctx, ff, recorded, 3)
	cancel()
	reg, ok = read().(*sip.Request)
	if !ok || reg.Method != sip.REGISTER {
		t.Fatal("missing virtual unregister")
	}
	send(sip.NewResponseFromRequest(reg, 200, "OK", nil))
}

func virtualUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func verifyVirtualPixels(t *testing.T, ctx context.Context, ff string, data []byte, minFrames int) {
	t.Helper()
	decoder := exec.CommandContext(ctx, ff, "-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0", "-an", "-vsync", "0", "-threads", "1", "-f", "framemd5", "pipe:1")
	decoder.Stdin = bytes.NewReader(data)
	digest, err := decoder.Output()
	if err != nil {
		t.Fatalf("decode cropped PS: %v", err)
	}
	if !bytes.Contains(digest, []byte("#dimensions 0: 80x50")) {
		t.Fatal("received original dimensions instead of 80x50 crop")
	}
	count := 0
	unique := make(map[string]bool)
	for line := range strings.SplitSeq(string(digest), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, hash, ok := strings.Cut(line, ",")
		if !ok {
			t.Fatal("invalid framemd5 output")
		}
		fields := strings.Split(hash, ",")
		unique[strings.TrimSpace(fields[len(fields)-1])] = true
		count++
	}
	if count < minFrames || len(unique) < 2 {
		t.Fatalf("cropped PS stalled: %d frames, %d unique", count, len(unique))
	}
}
