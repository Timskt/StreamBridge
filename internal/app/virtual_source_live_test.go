//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/virtualsource"
)

func TestAssetSourceSharesLiveGBAndRTSP(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			testAssetSourceSharesLiveGBAndRTSP(t, codec)
		})
	}
}

func testAssetSourceSharesLiveGBAndRTSP(t *testing.T, codec media.Codec) {
	t.Helper()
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
	if codec == media.CodecH265 {
		if err := virtualsource.CheckHEVC(); err != nil {
			t.Skip(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	fixture := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=80x50:r=10:d=1.2",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=0.7", "-c:v", "libx264", "-threads", "1", "-g", "12", "-bf", "2", "-c:a", "aac", filepath.Join(root, "live.mp4"))
	if out, err := fixture.CombinedOutput(); err != nil {
		t.Fatalf("generate local video: %v (%s)", err, out)
	}
	platform := assetTestPlatform{t: t, udp: virtualUDP(t), sipAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}}
	route := config.RTSPOutput{Path: "/asset", Username: "viewer", Password: "fixture-only"}
	cfg := config.Config{
		LogLevel: "error", RTSPListen: fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		SIP: config.SIPConfig{ListenAddress: platform.sipAddr.String(), RTPListenIP: "127.0.0.1"},
		Sources: []config.Source{{ID: "local", IdleTimeoutSecs: 1,
			VirtualSource: &config.VirtualSource{File: "live.mp4", VideoCodec: strings.ToLower(string(codec)), Audio: "g711a", Width: 80, Height: 50, FPS: 10, BitrateKbps: 100},
			RTSPOutputs:   []config.RTSPOutput{route},
			Targets: []config.Platform{{ID: "gb", Server: platform.udp.LocalAddr().String(), ServerID: "server", Domain: "test",
				DeviceID: "asset-device", ChannelID: "asset-video", Username: "fixture", Password: "fixture-only"}},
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
		case <-time.After(4 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	platform.register()
	in := gateway.inputs["local"]
	if in.virtual == nil || in.virtual.PID() != 0 || in.virtual.Starts() != 0 {
		t.Fatal("asset source is absent or consumed encoder resources before demand")
	}
	client, capture := setupAssetRTSP(t, cfg.RTSPListen, route, codec, true)
	capture.play(t, client)
	capture.wait(t, 4)
	pid := in.virtual.PID()
	if pid == 0 || in.virtual.Starts() != 1 {
		t.Fatal("RTSP demand did not start exactly one shared encoder")
	}
	ps := platform.play()
	if in.virtual.PID() != pid || in.virtual.Starts() != 1 || !in.source.Fanout.PSActive() || !in.source.Fanout.UnitsActive() {
		t.Fatal("GB and RTSP did not share one virtual source encoder")
	}
	platform.send(platform.request(sip.BYE, 2))
	platform.response(200)
	if in.source.Fanout.PSActive() || !in.source.Fanout.UnitsActive() {
		t.Fatal("BYE did not independently release the GB subscriber")
	}
	capture.wait(t, 6)
	client.Close()
	verifyVirtualPixels(t, ctx, ffmpeg, ps, 18)
	capture.verify(t, ctx, ffmpeg)
	// The route keeps its AU subscription for 10 s. Only then can the
	// virtual source enter its own 1 s idle grace and stop the encoder.
	deadline := time.Now().Add(14 * time.Second)
	for (in.virtual.PID() != 0 || in.source.Fanout.Active()) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if in.virtual.PID() != 0 || in.source.Fanout.Active() || in.virtual.Starts() != 1 {
		t.Fatal("encoder or subscription did not return to idle")
	}
	cancel()
	platform.register()
}

type assetTestPlatform struct {
	t       *testing.T
	udp     *net.UDPConn
	sipAddr *net.UDPAddr
	tag     string
	suffix  string
}

func (p *assetTestPlatform) send(msg sip.Message) {
	if _, err := p.udp.WriteToUDP([]byte(msg.String()), p.sipAddr); err != nil {
		p.t.Fatal(err)
	}
}

func (p *assetTestPlatform) read() sip.Message {
	if err := p.udp.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		p.t.Fatal(err)
	}
	var buf [8192]byte
	n, peer, err := p.udp.ReadFromUDP(buf[:])
	if err != nil || peer.String() != p.sipAddr.String() {
		p.t.Fatalf("read gateway SIP: %v", err)
	}
	message, err := sip.ParseMessage(buf[:n])
	if err != nil {
		p.t.Fatal(err)
	}
	return message
}

func (p *assetTestPlatform) register() {
	reg, ok := p.read().(*sip.Request)
	if !ok || reg.Method != sip.REGISTER || reg.From().Address.User != "asset-device"+p.suffix {
		p.t.Fatal("missing virtual source REGISTER")
	}
	p.send(sip.NewResponseFromRequest(reg, 200, "OK", nil))
}

func (p *assetTestPlatform) response(code int) *sip.Response {
	reply, _ := p.read().(*sip.Response)
	if reply == nil || reply.StatusCode != code {
		p.t.Fatalf("missing SIP %d", code)
	}
	return reply
}

func (p *assetTestPlatform) request(method sip.RequestMethod, seq uint32) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: "asset-device" + p.suffix, Host: "127.0.0.1", Port: p.sipAddr.Port})
	req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP "+p.udp.LocalAddr().String()+";branch="+sip.GenerateBranch()+";rport"))
	req.AppendHeader(sip.NewHeader("From", "<sip:server"+p.suffix+"@test>;tag=asset-peer"))
	to := "<sip:asset-video" + p.suffix + "@test>"
	if p.tag != "" {
		to += ";tag=" + p.tag
	}
	req.AppendHeader(sip.NewHeader("To", to))
	req.AppendHeader(sip.NewHeader("Call-ID", "asset-source-wire"))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
	req.SetBody(nil)
	return req
}

func (p *assetTestPlatform) play() []byte {
	t := p.t
	receiver := virtualUDP(t)
	invite := p.request(sip.INVITE, 1)
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
	p.send(invite)
	p.response(100)
	p.tag, _ = p.response(200).To().Params.Get("tag")
	ackAt := time.Now()
	p.send(p.request(sip.ACK, 1))
	if err := receiver.SetReadDeadline(time.Now().Add(6 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var ps bytes.Buffer
	var wire [2048]byte
	var video, audio []gbSceneStamp
	var previousSeq uint16
	for i := 0; len(video) < 18; i++ {
		n, err := receiver.Read(wire[:])
		if err != nil {
			t.Fatalf("read GB media after %d pictures: %v", len(video), err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(wire[:n]); err != nil {
			t.Fatal(err)
		}
		if packet.SSRC != 100000011 || packet.PayloadType != 96 || i > 0 && packet.SequenceNumber != previousSeq+1 {
			t.Fatal("GB RTP identity or sequence changed")
		}
		previousSeq = packet.SequenceNumber
		ps.Write(packet.Payload)
		stamp := gbSceneStamp{pts: packet.Timestamp, at: time.Now()}
		if packet.Marker {
			video = append(video, stamp)
		} else if sound := readGBSceneAudio(t, packet.Payload, packet.Timestamp); sound != nil {
			audio = append(audio, stamp)
		}
	}
	var gap, skew time.Duration
	for i := 1; i < len(video); i++ {
		if video[i].pts-video[i-1].pts != 9000 {
			t.Fatal("GB picture PTS changed cadence")
		}
		gap = max(gap, video[i].at.Sub(video[i-1].at))
		nearest := time.Second
		for _, sample := range audio {
			nearest = min(nearest, gbSceneDuration(gbSceneAbs(int32(sample.pts-video[i].pts))))
		}
		skew = max(skew, nearest)
	}
	for i := 1; i < len(audio); i++ {
		if audio[i].pts-audio[i-1].pts != 1800 {
			t.Fatal("GB audio PTS changed cadence")
		}
	}
	if len(audio) < 75 || gap > 400*time.Millisecond || skew > 40*time.Millisecond || video[0].at.Sub(ackAt) > 2*time.Second {
		t.Fatalf("GB cadence: audio=%d, max picture gap=%s, A/V skew=%s, first frame=%s", len(audio), gap, skew, video[0].at.Sub(ackAt))
	}
	t.Logf("GB %d pictures, %d PCMA packets, ACK to picture %s, max gap %s, nearest A/V skew %s", len(video), len(audio), video[0].at.Sub(ackAt), gap, skew)
	return ps.Bytes()
}

type assetRTSPCapture struct {
	mu           sync.Mutex
	codec        media.Codec
	video        bytes.Buffer
	changed      chan struct{}
	frames       int
	audio        int
	lastVideo    uint32
	lastAudio    uint32
	audioCut     bool // an explicit rebind can retire the tail of one picture
	postCutIDR   bool
	maxAudioStep uint32
	started      time.Time
	firstPicture time.Time
	lastPicture  time.Time
	maxGap       time.Duration
	firstVideoTS uint32
	videoSSRC    uint32
	lastSeq      uint16
	gotPackets   bool
	err          error
}

func playAssetRTSP(t *testing.T, address string, route config.RTSPOutput) (*gortsplib.Client, *assetRTSPCapture) {
	t.Helper()
	client, capture := setupAssetRTSP(t, address, route, media.CodecH264, true)
	capture.play(t, client)
	return client, capture
}

func setupAssetRTSP(t *testing.T, address string, route config.RTSPOutput, codec media.Codec, pcma bool) (*gortsplib.Client, *assetRTSPCapture) {
	t.Helper()
	protocol := gortsplib.ProtocolTCP
	client := &gortsplib.Client{Scheme: "rtsp", Host: address, Protocol: &protocol, ReadTimeout: 4 * time.Second, WriteTimeout: 4 * time.Second}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	addressURL, err := base.ParseURL((&url.URL{Scheme: "rtsp", Host: address, Path: route.Path, User: url.UserPassword(route.Username, route.Password)}).String())
	if err != nil {
		t.Fatal(err)
	}
	desc, _, err := client.Describe(addressURL)
	if err != nil {
		t.Fatalf("describe virtual asset route: %v", err)
	}
	var video format.Format
	var decoder interface {
		Decode(*rtp.Packet) ([][]byte, error)
	}
	if codec == media.CodecH265 {
		var track *format.H265
		if desc.FindFormat(&track) == nil {
			t.Fatal("RTSP SDP lacks the requested H.265 track")
		}
		video = track
		decoder, err = track.CreateDecoder()
	} else {
		var track *format.H264
		if desc.FindFormat(&track) == nil {
			t.Fatal("RTSP SDP lacks the requested H.264 track")
		}
		video = track
		decoder, err = track.CreateDecoder()
	}
	var audio *format.G711
	if (desc.FindFormat(&audio) != nil) != pcma || pcma && (audio.PayloadType() != 8 || audio.ClockRate() != 8000) {
		t.Fatal("RTSP SDP did not match requested audio track")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	capture := &assetRTSPCapture{codec: codec, changed: make(chan struct{}, 1)}
	client.OnPacketRTPAny(func(_ *description.Media, track format.Format, packet *rtp.Packet) {
		capture.mu.Lock()
		defer capture.mu.Unlock()
		if track == video {
			if !capture.gotPackets {
				capture.gotPackets = true
				capture.videoSSRC = packet.SSRC
			} else if packet.SSRC != capture.videoSSRC || packet.SequenceNumber != capture.lastSeq+1 {
				capture.err = errors.New("RTSP video SSRC or packet sequence changed")
			}
			capture.lastSeq = packet.SequenceNumber
			unit, err := decoder.Decode(packet)
			if errors.Is(err, rtph264.ErrMorePacketsNeeded) || errors.Is(err, rtph265.ErrMorePacketsNeeded) {
				return
			}
			if err != nil {
				capture.err = err
				return
			}
			now := time.Now()
			if capture.audioCut && (media.AccessUnit{Codec: codec, NALUs: unit, Random: true}).DecodableKeyframe() {
				capture.audioCut, capture.postCutIDR = false, true
			}
			if capture.frames == 0 {
				first := media.AccessUnit{Codec: codec, NALUs: unit, Random: true}
				if !first.DecodableKeyframe() {
					capture.err = errors.New("first RTSP picture lacks parameter sets or a random-access picture")
				}
				capture.firstPicture, capture.firstVideoTS = now, packet.Timestamp
			} else {
				if packet.Timestamp-capture.lastVideo != 9000 {
					capture.err = errors.New("RTSP video cadence changed")
				}
				capture.maxGap = max(capture.maxGap, now.Sub(capture.lastPicture))
			}
			capture.lastPicture = now
			annexB, err := h264.AnnexB(unit).Marshal()
			if err != nil {
				capture.err = err
				return
			}
			capture.video.Write(annexB)
			capture.frames++
			capture.lastVideo = packet.Timestamp
			select {
			case capture.changed <- struct{}{}:
			default:
			}
		} else if track == audio {
			step := packet.Timestamp - capture.lastAudio
			if capture.audio > 0 {
				capture.maxAudioStep = max(capture.maxAudioStep, step)
			}
			// This fixture has five G.711 packets per picture. Permit just
			// one incomplete interval at the first IDR of an explicit rebind.
			atCut := capture.postCutIDR && step >= 160 && step <= 6*160 && step%160 == 0
			if len(packet.Payload) != 160 || capture.audio > 0 && step != 160 && !atCut {
				capture.err = fmt.Errorf("RTSP PCMA packet %d has size %d and step %d", capture.audio, len(packet.Payload), packet.Timestamp-capture.lastAudio)
			}
			capture.postCutIDR = false
			capture.audio++
			capture.lastAudio = packet.Timestamp
		}
	})
	return client, capture
}

func (c *assetRTSPCapture) play(t *testing.T, client *gortsplib.Client) {
	t.Helper()
	c.mu.Lock()
	c.started = time.Now()
	c.mu.Unlock()
	if _, err := client.Play(nil); err != nil {
		t.Fatal(err)
	}
}

func (c *assetRTSPCapture) wait(t *testing.T, additional int) {
	t.Helper()
	c.mu.Lock()
	target := c.frames + additional
	c.mu.Unlock()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		c.mu.Lock()
		frames, err := c.frames, c.err
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if frames >= target {
			return
		}
		select {
		case <-c.changed:
		case <-timer.C:
			t.Fatalf("RTSP stopped at frame %d before %d", frames, target)
		}
	}
}

func (c *assetRTSPCapture) verify(t *testing.T, ctx context.Context, ffmpeg string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil || c.frames < 28 || c.audio < 125 {
		t.Fatalf("RTSP incomplete: %d frames, %d audio, %v", c.frames, c.audio, c.err)
	}
	hashes := c.decode(t, ctx, ffmpeg, "80x50")
	var changed int
	for _, hash := range hashes[1:] {
		if !bytes.Equal(hashes[0], hash) {
			changed++
		}
	}
	if changed < 20 {
		t.Fatalf("RTSP decoded %d frames with only %d differing pictures", c.frames, changed)
	}
	t.Logf("RTSP decoded %d pictures, %d differed from the first, %d PCMA packets, encoder reclaimed after BYE and RTSP close", c.frames, changed, c.audio)
}

func (c *assetRTSPCapture) decode(t *testing.T, ctx context.Context, ffmpeg, dimensions string) [][]byte {
	t.Helper()
	input := "h264"
	if c.codec == media.CodecH265 {
		input = "hevc"
	}
	decode := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-f", input, "-threads", "1", "-i", "pipe:0", "-an", "-vsync", "0", "-threads", "1", "-f", "framemd5", "pipe:1")
	decode.Stdin = bytes.NewReader(c.video.Bytes())
	checksums, err := decode.Output()
	if err != nil || !bytes.Contains(checksums, []byte("#dimensions 0: "+dimensions)) {
		t.Fatalf("RTSP frames did not decode at %s: %v", dimensions, err)
	}
	var hashes [][]byte
	for line := range bytes.SplitSeq(checksums, []byte{'\n'}) {
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		hash := bytes.TrimSpace(line[bytes.LastIndexByte(line, ',')+1:])
		hashes = append(hashes, hash)
	}
	if len(hashes) != c.frames || len(hashes) == 0 {
		t.Fatalf("RTSP decoded %d of %d frames", len(hashes), c.frames)
	}
	return hashes
}
