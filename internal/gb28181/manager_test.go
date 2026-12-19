package gb28181

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/media"
)

func TestManagerRegistersAndAcceptsInvite(t *testing.T) {
	platformPort := freeUDPPort(t)
	gatewayPort := freeUDPPort(t)
	rtpPort := freeUDPPort(t)

	platformCtx, platformCancel := context.WithCancel(context.Background())
	defer platformCancel()
	platformUA, err := sipgo.NewUA(sipgo.WithUserAgent("fake-platform"))
	if err != nil {
		t.Fatal(err)
	}
	defer platformUA.Close()
	platformServer, err := sipgo.NewServer(platformUA)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(chan struct{}, 1)
	platformMessages := make(chan string, 8)
	platformServer.OnRegister(func(req *sip.Request, tx sip.ServerTransaction) {
		header := req.GetHeader("Authorization")
		if header == nil {
			challenge := digest.Challenge{Realm: "test-realm", Nonce: "test-nonce", Algorithm: "MD5"}
			response := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
			response.AppendHeader(sip.NewHeader("WWW-Authenticate", challenge.String()))
			_ = tx.Respond(response)
			return
		}
		credentials, parseErr := digest.ParseCredentials(header.Value())
		if parseErr != nil || credentials.Username != "device" {
			_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden", nil))
			return
		}
		expected, digestErr := digest.Digest(&digest.Challenge{Realm: "test-realm", Nonce: "test-nonce", Algorithm: "MD5"}, digest.Options{
			Method: "REGISTER", URI: credentials.URI, Username: "device", Password: "secret",
		})
		if digestErr != nil || expected.Response != credentials.Response {
			_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden", nil))
			return
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
		select {
		case registered <- struct{}{}:
		default:
		}
	})
	platformServer.OnMessage(func(req *sip.Request, tx sip.ServerTransaction) {
		select {
		case platformMessages <- string(req.Body()):
		default:
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
	})
	platformErr := make(chan error, 1)
	go func() {
		platformErr <- platformServer.ListenAndServe(platformCtx, "udp", net.JoinHostPort("127.0.0.1", itoa(platformPort)))
	}()
	defer func() {
		platformCancel()
		select {
		case err := <-platformErr:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("fake platform did not stop before test cleanup")
		}
	}()

	manager, err := NewManager(config.SIPConfig{
		ListenAddress: net.JoinHostPort("127.0.0.1", itoa(gatewayPort)),
		AdvertisedIP:  "127.0.0.1",
		RTPListenIP:   "127.0.0.1",
		RTPPortMin:    rtpPort,
		RTPPortMax:    rtpPort + 10,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	fanout := media.NewFanout(16)
	target := config.Platform{
		ID: "platform", Server: net.JoinHostPort("127.0.0.1", itoa(platformPort)),
		ServerID: "platform-id", Domain: "test-domain", DeviceID: "device", ChannelID: "channel",
		Username: "device", Password: "secret", RegisterExpires: 60, KeepaliveSeconds: 5,
	}
	manager.AddTarget("source", target, fanout)
	ptzCalls := make(chan control.PTZMotion, 1)
	manager.AddControl("source", &fakePTZController{calls: ptzCalls})
	managerCtx, managerCancel := context.WithCancel(context.Background())
	managerErr := make(chan error, 1)
	go func() { managerErr <- manager.Run(managerCtx) }()
	defer func() {
		managerCancel()
		select {
		case err := <-managerErr:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("gateway did not stop before test cleanup")
		}
	}()
	select {
	case <-registered:
	case <-time.After(3 * time.Second):
		t.Fatal("gateway did not complete SIP registration")
	}

	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	fakeClientUA, err := sipgo.NewUA(sipgo.WithUserAgent("fake-platform-client"))
	if err != nil {
		t.Fatal(err)
	}
	defer fakeClientUA.Close()
	fakeClient, err := sipgo.NewClient(fakeClientUA, sipgo.WithClientHostname("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	recipient := sip.Uri{Scheme: "sip", User: "device", Host: "127.0.0.1", Port: gatewayPort}
	invite := sip.NewRequest(sip.INVITE, recipient)
	invite.SetTransport("UDP")
	invite.AppendHeader(sip.NewHeader("To", "<sip:device@test-domain>"))
	invite.AppendHeader(sip.NewHeader("From", "<sip:platform-id@test-domain>;tag=test"))
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte("v=0\r\n" +
		"o=platform 1 1 IN IP4 127.0.0.1\r\n" +
		"s=Play\r\n" +
		"c=IN IP4 127.0.0.1\r\n" +
		"t=0 0\r\n" +
		"m=video " + itoa(receiver.LocalAddr().(*net.UDPAddr).Port) + " RTP/AVP 96\r\n" +
		"a=rtpmap:96 PS/90000\r\n" +
		"a=recvonly\r\n" +
		"y=0100000011\r\n"))
	response, err := fakeClient.Do(context.Background(), invite)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || !strings.Contains(string(response.Body()), "a=rtpmap:96 PS/90000") {
		t.Fatalf("unexpected INVITE response %d: %s", response.StatusCode, response.Body())
	}
	publishTestKeyframe(t, fanout)
	if err := receiver.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	packetData := make([]byte, 2048)
	n, _, err := receiver.ReadFromUDP(packetData)
	if err != nil {
		t.Fatal(err)
	}
	var packet rtp.Packet
	if err := packet.Unmarshal(packetData[:n]); err != nil {
		t.Fatal(err)
	}
	if packet.SSRC != 100000011 || len(packet.Payload) < 4 || string(packet.Payload[:4]) != "\x00\x00\x01\xba" {
		t.Fatalf("unexpected output RTP packet: ssrc=%d payload=%x", packet.SSRC, packet.Payload[:min(8, len(packet.Payload))])
	}

	controlRequest := sip.NewRequest(sip.MESSAGE, recipient)
	controlRequest.SetTransport("UDP")
	controlRequest.AppendHeader(sip.NewHeader("To", "<sip:device@test-domain>"))
	controlRequest.AppendHeader(sip.NewHeader("From", "<sip:platform-id@test-domain>;tag=test"))
	controlRequest.AppendHeader(sip.NewHeader("Content-Type", "Application/MANSCDP+xml"))
	controlRequest.SetBody([]byte(fmt.Sprintf("<Control><CmdType>DeviceControl</CmdType><SN>42</SN><DeviceID>channel</DeviceID><PTZCmd>%s</PTZCmd><Info><ControlPriority>5</ControlPriority></Info></Control>", makePTZCmd(ptzPanRight|ptzTiltUp|ptzZoomIn, 255, 128, 0xF0))))
	controlResponse, err := fakeClient.Do(context.Background(), controlRequest)
	if err != nil || controlResponse.StatusCode != 200 {
		t.Fatalf("DeviceControl MESSAGE failed: response=%v error=%v", controlResponse, err)
	}
	select {
	case motion := <-ptzCalls:
		if motion.Pan != 1 || motion.Tilt <= 0.5 || motion.Zoom != 1 || motion.Stop {
			t.Fatalf("unexpected decoded PTZ motion: %+v", motion)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PTZ command was not dispatched to the camera adapter")
	}
	select {
	case responseXML := <-platformMessages:
		if !strings.Contains(responseXML, "<CmdType>DeviceControl</CmdType>") || !strings.Contains(responseXML, "<SN>42</SN>") || !strings.Contains(responseXML, "<Result>OK</Result>") {
			t.Fatalf("unexpected DeviceControl result: %s", responseXML)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DeviceControl result was not sent back to the platform")
	}
}

type fakePTZController struct {
	calls chan<- control.PTZMotion
}

func (f *fakePTZController) Execute(_ context.Context, motion control.PTZMotion) error {
	f.calls <- motion
	return nil
}

func (f *fakePTZController) Close() error { return nil }

func publishTestKeyframe(t *testing.T, fanout *media.Fanout) {
	t.Helper()
	muxer, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	frames, err := muxer.Mux(media.AccessUnit{
		Codec:  media.CodecH264,
		NALUs:  [][]byte{{0x67, 0x42, 0x00, 0x1f}, {0x68, 0xce, 0x06, 0xe2}, {0x65, 0x88, 0x84, 0x00}},
		PTS90k: 90000, DTS90k: 90000, Random: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range frames {
		fanout.Publish(frame)
	}
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func listenUDPAt(t *testing.T, port int) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	result := ""
	for value > 0 {
		result = string(rune('0'+value%10)) + result
		value /= 10
	}
	return result
}
