//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func TestWorkflowGBPlaybackSIPRTP(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("local FFmpeg required")
	}
	frames, format := directorH264Fixture(t)
	cameraURL, camera := startDirectorCamera(t, format, frames)
	registrar := workflowGBSocket(t)
	first, second := workflowGBSocket(t), workflowGBSocket(t)
	var gateway *net.UDPAddr
	s := startGBPlaybackEditorWith(t, func(_ *Server, cfg *config.Config) {
		var err error
		gateway, err = net.ResolveUDPAddr("udp4", cfg.SIP.ListenAddress)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Sources[0].URL = cameraURL
		cfg.Sources[0].IdleTimeoutSecs = 1
		for i := range cfg.Sources[0].Targets {
			target := &cfg.Sources[0].Targets[i]
			target.Server = registrar.LocalAddr().String()
			target.PlaybackPaused = false
			target.RegisterExpires = 60
			target.KeepaliveSeconds = 60
		}
	})
	send := func(req sip.Message) {
		t.Helper()
		if _, err := registrar.WriteToUDP([]byte(req.String()), gateway); err != nil {
			t.Fatal(err)
		}
	}
	read := func() sip.Message {
		t.Helper()
		if err := registrar.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var packet [8192]byte
		n, peer, err := registrar.ReadFromUDP(packet[:])
		if err != nil || !gateway.IP.Equal(peer.IP) || gateway.Port != peer.Port {
			t.Fatalf("invalid loopback SIP packet: %v", err)
		}
		message, err := sip.ParseMessage(packet[:n])
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	registered := map[string]bool{}
	for range 2 {
		request, ok := read().(*sip.Request)
		if !ok || request.Method != sip.REGISTER {
			t.Fatal("expected initial registration")
		}
		registered[request.From().Address.User] = true
		send(sip.NewResponseFromRequest(request, 200, "OK", nil))
	}
	if !registered["device-one"] || !registered["device-two"] {
		t.Fatal("both fake platform identities must register")
	}
	response := func(method sip.RequestMethod, call string, want int) *sip.Response {
		t.Helper()
		for range 6 {
			message := read()
			switch msg := message.(type) {
			case *sip.Request:
				// The manager may send a keepalive or terminate a retired dialog.
				send(sip.NewResponseFromRequest(msg, 200, "OK", nil))
			case *sip.Response:
				if msg.CallID().Value() == call && msg.CSeq().MethodName == method {
					if msg.StatusCode == want {
						return msg
					}
					if msg.StatusCode >= 200 {
						t.Fatalf("SIP %s for %s returned %d, want %d", method, call, msg.StatusCode, want)
					}
				}
			}
		}
		t.Fatalf("missing SIP %s %d for %s", method, want, call)
		return nil
	}
	request := func(method sip.RequestMethod, call, device, tag string, seq uint32) *sip.Request {
		req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: device, Host: "127.0.0.1", Port: gateway.Port})
		req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP "+registrar.LocalAddr().String()+";branch="+sip.GenerateBranch()+";rport"))
		req.AppendHeader(sip.NewHeader("From", "<sip:registrar@example>;tag=workflow-platform"))
		to := "<sip:" + device + "@example>"
		if tag != "" {
			to += ";tag=" + tag
		}
		req.AppendHeader(sip.NewHeader("To", to))
		req.AppendHeader(sip.NewHeader("Call-ID", call))
		req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
		req.SetBody(nil)
		return req
	}
	invite := func(call, device string, receiver *net.UDPConn, want int) string {
		t.Helper()
		req := request(sip.INVITE, call, device, "", 42)
		req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
		req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
		send(req)
		answer := response(sip.INVITE, call, want)
		tag, _ := answer.To().Params.Get("tag")
		if want == 200 {
			if tag == "" {
				t.Fatal("missing accepted dialog tag")
			}
			send(request(sip.ACK, call, device, tag, 42))
		}
		return tag
	}
	firstTag := invite("first", "device-one", first, 200)
	secondTag := invite("second", "device-two", second, 200)
	_, firstPS := workflowGBReadRTP(t, first, 0, 6)
	lastSecond, secondPS := workflowGBReadRTP(t, second, 0, 6)
	decodedArchive(t, firstPS, "320x180", 5)

	var revision uint64
	applyGraph := func(action string) {
		t.Helper()
		command := workflowGBPlaybackCommand{Source: "cam", ID: "primary", DeviceID: "device-one", Action: action}
		payload, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		graph := &workflowGraphDefinition{ID: "wire", Entry: "policy", Nodes: []automation.GraphNode{
			{ID: "policy", Action: workflowGBPlaybackAction, Payload: payload},
		}}
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: graph, Revision: &revision}, 200)
		revision++
		graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: graph.ID, EventID: "wire-" + action, Revision: &revision}, 200)
	}
	applyGraph("pause")
	send(request(sip.BYE, "first", "device-one", firstTag, 43))
	response(sip.BYE, "first", 481)
	blocked := workflowGBSocket(t)
	invite("blocked", "device-one", blocked, 480)
	if err := blocked.SetReadDeadline(time.Now().Add(180 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var probe [1500]byte
	var timedOut net.Error
	if _, err := blocked.Read(probe[:]); !errors.As(err, &timedOut) || !timedOut.Timeout() {
		t.Fatalf("paused target received a media packet: %v", err)
	}
	lastSecond, tail := workflowGBReadRTP(t, second, lastSecond, 6)
	secondPS = append(secondPS, tail...)
	applyGraph("resume")
	reopened := workflowGBSocket(t)
	reopenedTag := invite("reopened", "device-one", reopened, 200)
	_, reopenedPS := workflowGBReadRTP(t, reopened, 0, 6)
	_, tail = workflowGBReadRTP(t, second, lastSecond, 6)
	decodedArchive(t, append(secondPS, tail...), "320x180", 15)
	decodedArchive(t, reopenedPS, "320x180", 5)
	if camera.plays.Load() != 1 {
		t.Fatal("workflow override restarted the upstream shared pull")
	}
	send(request(sip.BYE, "reopened", "device-one", reopenedTag, 43))
	response(sip.BYE, "reopened", 200)
	send(request(sip.BYE, "second", "device-two", secondTag, 43))
	response(sip.BYE, "second", 200)
	if err := camera.waitForNoSessions(4 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func workflowGBSocket(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadBuffer(256 << 10); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func workflowGBReadRTP(t *testing.T, conn *net.UDPConn, previous uint32, count int) (uint32, []byte) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	var raw [2048]byte
	for i := 0; i < count; {
		n, err := conn.Read(raw[:])
		if err != nil {
			t.Fatalf("GB video stopped after %d frames: %v", i, err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(raw[:n]); err != nil || packet.SSRC != 100000011 || packet.PayloadType != 96 {
			t.Fatalf("invalid GB media packet: %v", err)
		}
		data.Write(packet.Payload)
		if packet.Marker {
			if previous != 0 && (int32(packet.Timestamp-previous) <= 0 || packet.Timestamp-previous > 18000) {
				t.Fatalf("GB video timestamps are discontinuous: previous=%d current=%d", previous, packet.Timestamp)
			}
			previous = packet.Timestamp
			i++
		}
	}
	return previous, data.Bytes()
}
