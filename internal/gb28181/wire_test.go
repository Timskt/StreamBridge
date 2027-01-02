package gb28181

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

// Use the actual UDP socket so assertions see sipgo's final headers, source
// address, transaction dispatch, and any unexpected retransmissions.
type testPlatform struct {
	*net.UDPConn
	gateway  *net.UDPAddr
	manager  *Manager
	fanout   *media.Fanout
	commands chan control.PTZMotion
	cancel   context.CancelFunc
	done     chan struct{}
	runErr   error
}

func startPlatform(t *testing.T, keepalive int) *testPlatform {
	t.Helper()
	return startPlatformWithAckTimeout(t, keepalive, 350*time.Millisecond)
}

func startPlatformWithAckTimeout(t *testing.T, keepalive int, timeout time.Duration) *testPlatform {
	return startPlatformWithFanout(t, keepalive, timeout, media.NewFanout(8))
}

func startPlatformWithFanout(t *testing.T, keepalive int, timeout time.Duration, fanout *media.Fanout) *testPlatform {
	t.Helper()
	target := config.Platform{
		ID: "platform", ServerID: "server", Domain: "domain",
		DeviceID: "device", ChannelID: "channel", RegistrationID: "aor",
		Username: "auth", Password: "fixture", RegisterExpires: 60, KeepaliveSeconds: keepalive,
	}
	return startPlatformWithTarget(t, timeout, fanout, target)
}

func startPlatformWithTarget(t *testing.T, timeout time.Duration, fanout *media.Fanout, target config.Platform) *testPlatform {
	t.Helper()
	return startPlatformWithChannels(t, timeout, fanout, target, nil)
}

func startPlatformWithChannels(t *testing.T, timeout time.Duration, fanout *media.Fanout, target config.Platform, channels map[string]Channel) *testPlatform {
	t.Helper()
	conn := listenUDPAt(t, 0)
	t.Cleanup(func() { conn.Close() })
	gateway := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}
	port := freeUDPPort(t)
	m, err := NewManager(config.SIPConfig{
		ListenAddress: gateway.String(), AdvertisedIP: "127.0.0.1", RTPListenIP: "127.0.0.1",
		RTPPortMin: port, RTPPortMax: port + 4,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.ackTimeout = timeout
	ctx, cancel := context.WithCancel(context.Background())
	p := &testPlatform{
		UDPConn: conn, gateway: gateway, manager: m, fanout: fanout,
		commands: make(chan control.PTZMotion, 4), cancel: cancel, done: make(chan struct{}),
	}
	target.Server = conn.LocalAddr().String()
	m.AddBinding(Binding{ID: "camera", Fanout: fanout, Targets: []config.Platform{target}, Channels: channels, Control: &fakePTZController{calls: p.commands}})
	go func() {
		defer close(p.done)
		p.runErr = m.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-p.done:
			if p.runErr != nil {
				t.Error(p.runErr)
			}
		case <-time.After(2 * time.Second):
			t.Error("manager failed to stop")
		}
	})
	return p
}

func (p *testPlatform) read(t *testing.T) sip.Message {
	t.Helper()
	if err := p.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8192)
	n, peer, err := p.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	if peer.String() != p.gateway.String() {
		t.Fatalf("SIP originated at %v, expected %v", peer, p.gateway)
	}
	msg, err := sip.ParseMessage(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func (p *testPlatform) send(t *testing.T, msg sip.Message) {
	t.Helper()
	if _, err := p.WriteToUDP([]byte(msg.String()), p.gateway); err != nil {
		t.Fatal(err)
	}
}

func (p *testPlatform) expect(t *testing.T, method sip.RequestMethod, status int) *sip.Response {
	t.Helper()
	msg := p.read(t)
	res, ok := msg.(*sip.Response)
	if !ok {
		t.Fatalf("expected %s %d, got a request", method, status)
	}
	if res.StatusCode != status || res.CSeq().MethodName != method {
		t.Fatalf("expected %s %d, got %s %d", method, status, res.CSeq().MethodName, res.StatusCode)
	}
	return res
}

func (p *testPlatform) register(t *testing.T) {
	t.Helper()
	req := p.read(t).(*sip.Request)
	if req.Method != sip.REGISTER {
		t.Fatal("expected REGISTER")
	}
	p.send(t, sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func (p *testPlatform) waitSignaling(t *testing.T, want status.GBSignaling) {
	t.Helper()
	var got status.GBSignaling
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if sample := p.manager.Snapshot().Sources[0].Targets[0].Signaling; sample != nil {
			got = *sample
			if got.Keepalives > 0 {
				if got.LastKeepaliveUnix <= 0 || got.LastKeepaliveUnix > time.Now().Unix() {
					t.Fatal("missing or invalid heartbeat confirmation time")
				}
				got.LastKeepaliveUnix = 0
			}
			if got == want {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("SIP exchange counters = %+v, want %+v", got, want)
}

func TestRegisterSequenceAndGrantedLifetimeOnWire(t *testing.T) {
	p := startPlatform(t, 1)
	var callID string
	branches := make(map[string]bool)
	var grantedAt time.Time
	for i, expires := range []string{"60", "120", "120", "2"} {
		req := p.read(t).(*sip.Request)
		if i == 3 {
			if req.Method != sip.MESSAGE || req.From().Address.User != "aor" || !strings.Contains(string(req.Body()), "<DeviceID>device</DeviceID>") {
				t.Fatal("expected Keepalive with registration From and plain device ID")
			}
			// Leave the MESSAGE unanswered. It must not stall lease renewal.
			req = p.read(t).(*sip.Request)
			if elapsed := time.Since(grantedAt); elapsed >= 2*time.Second {
				t.Fatalf("registration renewed too late after %v", elapsed)
			}
		}
		if i == 0 {
			callID = req.CallID().Value()
		}
		if req.Method != sip.REGISTER || req.CallID().Value() != callID || req.CSeq().SeqNo != uint32(i+1) || req.CSeq().MethodName != sip.REGISTER {
			t.Fatalf("unexpected REGISTER identity/sequence at attempt %d", i+1)
		}
		branch, _ := req.Via().Params.Get("branch")
		if len(req.GetHeaders("Via")) != 1 || branch == "" || branches[branch] {
			t.Fatal("expected one fresh Via per transaction")
		}
		branches[branch] = true
		if req.Recipient.User != "" || req.To().Address.User != "aor" || req.From().Address.User != "aor" || req.Contact().Address.User != "aor" || req.Contact().Address.Port != p.gateway.Port || headerValue(req, "Expires") != expires {
			t.Fatalf("wrong AOR, Contact, or lifetime at step %d", i)
		}
		switch i {
		case 0:
			res := sip.NewResponseFromRequest(req, 423, "Interval Too Brief", nil)
			res.AppendHeader(sip.NewHeader("Min-Expires", "120"))
			p.send(t, res)
		case 1:
			res := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
			res.AppendHeader(sip.NewHeader("WWW-Authenticate", `Digest realm="domain", nonce="nonce", qop="auth"`))
			p.send(t, res)
		case 2:
			credentials, err := digest.ParseCredentials(headerValue(req, "Authorization"))
			if err != nil || credentials.Username != "auth" || credentials.URI != req.Recipient.String() {
				t.Fatal("wrong Digest identity or URI")
			}
			res := sip.NewResponseFromRequest(req, 200, "OK", nil)
			res.AppendHeader(sip.NewHeader("Expires", "90"))
			res.AppendHeader(sip.NewHeader("Contact", "<sip:other@127.0.0.1>;expires=1"))
			res.AppendHeader(sip.NewHeader("Contact", req.Contact().Value()+";expires=2"))
			grantedAt = time.Now()
			p.send(t, res)
		case 3:
			p.send(t, sip.NewResponseFromRequest(req, 200, "OK", nil))
		}
	}
	p.waitSignaling(t, status.GBSignaling{Registrations: 2, KeepaliveFailures: 1})
}

func TestSignalingCountsOnlyCompletedExchanges(t *testing.T) {
	p := startPlatform(t, 1)
	first := p.read(t).(*sip.Request)
	p.send(t, sip.NewResponseFromRequest(first, 503, "Temporarily unavailable", nil))
	p.waitSignaling(t, status.GBSignaling{RegistrationFailures: 1})
	previous := p.manager.Snapshot().Sources[0].Targets[0].Signaling
	p.register(t)
	heartbeat := p.read(t).(*sip.Request)
	if heartbeat.Method != sip.MESSAGE || !bytes.Contains(heartbeat.Body(), []byte("Keepalive")) {
		t.Fatal("missing heartbeat after recovery")
	}
	p.send(t, sip.NewResponseFromRequest(heartbeat, 200, "OK", nil))
	p.waitSignaling(t, status.GBSignaling{RegistrationFailures: 1, Registrations: 1, Keepalives: 1})
	if *previous != (status.GBSignaling{RegistrationFailures: 1}) {
		t.Fatal("a later exchange modified the historical sample")
	}
	p.cancel()
	p.register(t)
}

func (p *testPlatform) request(method sip.RequestMethod, tag, localTag, branch string, seq uint32) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: "aor", Host: "127.0.0.1", Port: p.gateway.Port})
	req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP "+p.LocalAddr().String()+";branch="+branch+";rport"))
	req.AppendHeader(sip.NewHeader("From", "<sip:server@domain>;tag="+tag))
	to := "<sip:channel@domain>"
	if localTag != "" {
		to += ";tag=" + localTag
	}
	req.AppendHeader(sip.NewHeader("To", to))
	req.AppendHeader(sip.NewHeader("Call-ID", "shared-call-id"))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
	req.SetBody(nil)
	return req
}

func (p *testPlatform) invite(t *testing.T, tag, branch string, receiver *net.UDPConn) {
	t.Helper()
	req := p.request(sip.INVITE, tag, "", branch, 42)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
	p.send(t, req)
	p.expect(t, sip.INVITE, 100)
}

func TestPendingTCPReservesCapacityWithoutBuffering(t *testing.T) {
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 1})
	p := startPlatformWithFanout(t, 60, 2*time.Second, fanout)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	invite := p.request(sip.INVITE, "waiting", "", sip.GenerateBranch(), 42)
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video 50000 TCP/RTP/AVP 96\r\na=setup:passive\r\n"))
	p.send(t, invite)
	p.expect(t, sip.INVITE, 100)
	res := p.expect(t, sip.INVITE, 200)
	local, _ := res.To().Params.Get("tag")
	for range 6 {
		publishTestKeyframe(t, fanout)
	}
	pending := p.manager.Snapshot()
	if fanout.Active() || fanout.Overflows() != 0 || pending.Sources[0].Sessions != 0 || len(pending.Playbacks) != 1 || pending.Playbacks[0].Stage != "waiting_ack" || pending.Playbacks[0].Queue != (media.QueueStats{}) {
		t.Fatal("media was activated before ACK")
	}
	p.invite(t, "full", sip.GenerateBranch(), receiver)
	p.expect(t, sip.INVITE, 503)
	p.send(t, p.request(sip.BYE, "waiting", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	p.invite(t, "reopened", sip.GenerateBranch(), receiver)
	res = p.expect(t, sip.INVITE, 200)
	local, _ = res.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "reopened", local, sip.GenerateBranch(), 42))
	publishTestKeyframe(t, fanout)
	assertPSRTP(t, receiver, 100000011)
	deadline := time.Now().Add(time.Second)
	for {
		target := p.manager.Snapshot().Sources[0].Targets[0]
		if target.Sessions == 1 && target.VideoFrames == 1 && target.LastSentSeconds <= 1 && target.QueuedFrames == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("unexpected new output snapshot %+v", target)
		}
		time.Sleep(time.Millisecond)
	}
	p.send(t, p.request(sip.BYE, "reopened", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	if fanout.Active() || p.manager.Snapshot().Sources[0].Sessions != 0 {
		t.Fatal("BYE did not release reopened call")
	}
	p.cancel()
	p.register(t)
}

func TestPrivateViewerTransportLifecycle(t *testing.T) {
	for _, outcome := range []string{"missing_ack", "dial_failure", "tcp_eof", "udp_ack"} {
		t.Run(outcome, func(t *testing.T) {
			factory := media.NewFanout(4)
			private := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: 1})
			ended := make(chan struct{})
			private.SetViewerDone(ended)
			released := make(chan struct{})
			factory.SetViewerFactory("", func(ctx context.Context) (*media.Fanout, func(), error) {
				return private, func() {
					if ctx.Err() == nil || private.Active() {
						t.Error("released an active viewer")
					}
					close(released)
				}, nil
			})
			p := startPlatformWithFanout(t, 60, 350*time.Millisecond, factory)
			p.register(t)
			var receiver *net.UDPConn
			var listener *net.TCPListener
			if outcome == "udp_ack" {
				receiver = listenUDPAt(t, 0)
				defer receiver.Close()
				p.invite(t, outcome, sip.GenerateBranch(), receiver)
			} else {
				var err error
				listener, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				req := p.request(sip.INVITE, outcome, "", sip.GenerateBranch(), 42)
				req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
				req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\n", listener.Addr().(*net.TCPAddr).Port)))
				p.send(t, req)
				p.expect(t, sip.INVITE, 100)
			}
			res := p.expect(t, sip.INVITE, 200)
			local, _ := res.To().Params.Get("tag")
			row := p.manager.Snapshot().Playbacks[0]
			if private.KeyframeEpoch() > 0 || private.Active() || row.Stage != "waiting_ack" || row.Queue != (media.QueueStats{}) {
				t.Fatal("private playback started before ACK")
			}
			if outcome == "dial_failure" {
				if err := listener.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if outcome != "missing_ack" {
				p.send(t, p.request(sip.ACK, outcome, local, sip.GenerateBranch(), 42))
			}
			if outcome == "tcp_eof" {
				if err := listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
					t.Fatal(err)
				}
				conn, err := listener.Accept()
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				select {
				case <-private.Changes():
				case <-time.After(time.Second):
					t.Fatal("connected TCP viewer never activated")
				}
				publishTestKeyframe(t, private)
				close(ended)
				if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(io.LimitReader(conn, 4096))
				if err != nil || len(data) <= 14 || int(binary.BigEndian.Uint16(data)) != len(data)-2 {
					t.Fatalf("final RTP record incomplete: %d bytes, %v", len(data), err)
				}
			}
			if receiver != nil {
				select {
				case <-private.Changes():
				case <-time.After(time.Second):
					t.Fatal("ACK did not activate private UDP")
				}
				publishTestKeyframe(t, private)
				assertPSRTP(t, receiver, 100000011)
				close(ended)
			}
			select {
			case <-released:
			case <-time.After(3 * time.Second):
				t.Fatal("retained viewer permit")
			}
			if outcome != "tcp_eof" && receiver == nil && private.KeyframeEpoch() != 0 {
				t.Fatal("unconnected viewer requested a keyframe")
			}
			probe, ok := private.Reserve(t.Context())
			if !ok {
				t.Fatal("subscription capacity not returned")
			}
			probe.Stop()
			p.send(t, p.request(sip.BYE, outcome, local, sip.GenerateBranch(), 43))
			p.expect(t, sip.BYE, 481)
			p.cancel()
			p.register(t)
		})
	}
}

func TestActiveTCPMediaOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	reg := p.read(t).(*sip.Request)
	response := sip.NewResponseFromRequest(reg, 200, "OK", nil)
	response.Via().Params.Add("received", "192.0.2.30")
	response.Via().Params.Add("rport", "45678")
	p.send(t, response)
	target := p.manager.targets[0]
	deadline := time.Now().Add(time.Second)
	for {
		target.addressMu.RLock()
		observed := target.observedAddress
		target.addressMu.RUnlock()
		if observed.IsValid() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("REGISTER did not record the observed SIP address")
		}
		time.Sleep(time.Millisecond)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	req := p.request(sip.INVITE, "tcp", "", sip.GenerateBranch(), 42)
	req.Recipient.Host, req.Recipient.Port = "192.0.2.30", 45678
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 98\r\na=setup:passive\r\na=connection:new\r\na=rtpmap:98 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", listener.Addr().(*net.TCPAddr).Port)))
	p.send(t, req)
	p.expect(t, sip.INVITE, 100)
	res := p.expect(t, sip.INVITE, 200)
	if res.Contact().Address.String() != "sip:aor@192.0.2.30:45678" {
		t.Fatal("dialog Contact did not match the NAT binding")
	}
	if uri, mode := target.dialogContact(sip.Uri{Host: "192.0.2.31", Port: 45678}); uri != target.contactURI() || mode != "configured" {
		t.Fatal("used NAT binding for an unrelated recipient")
	}
	if call := p.manager.Snapshot().Playbacks[0]; call.ContactMode != "register" || call.ResponseRoute != "source" {
		t.Fatalf("incorrect reply diagnostics: %+v", call)
	}
	for _, line := range []string{"m=video 9 TCP/RTP/AVP 98", "a=setup:active", "a=connection:new", "a=sendonly", "y=0100000011"} {
		if !strings.Contains(string(res.Body()), line+"\r\n") {
			t.Fatalf("missing SDP answer line %s", line)
		}
	}
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if early, err := listener.Accept(); err == nil {
		early.Close()
		t.Fatal("TCP media dialed before ACK")
	} else if e, ok := err.(net.Error); !ok || !e.Timeout() {
		t.Fatal(err)
	}
	// The first record after a delayed ACK must be the fresh frame below.
	publishTestKeyframe(t, p.fanout)
	local, _ := res.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "tcp", local, sip.GenerateBranch(), 42))
	if err := listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ps := append([]byte{0, 0, 1, 0xba}, bytes.Repeat([]byte{0x55}, 2800)...)
	p.fanout.Publish(media.PSFrame{Payload: ps, Timestamp90k: 90000, Random: true, Marker: true})
	var got []byte
	for seq := 0; seq < 3; seq++ {
		var size uint16
		if err := binary.Read(conn, binary.BigEndian, &size); err != nil {
			t.Fatal(err)
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(conn, data); err != nil {
			t.Fatal(err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(data); err != nil {
			t.Fatal(err)
		}
		if packet.PayloadType != 98 || packet.SSRC != 100000011 || packet.SequenceNumber != uint16(seq) || packet.Timestamp != 90000 || packet.Marker != (seq == 2) {
			t.Fatalf("bad RTP header %+v", packet.Header)
		}
		got = append(got, packet.Payload...)
	}
	if !bytes.Equal(got, ps) {
		t.Fatal("TCP framing corrupted the PS payload")
	}
	p.send(t, p.request(sip.BYE, "tcp", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected TCP close after BYE, got %v", err)
	}
}

func TestIdleTCPReceiverCloseReleasesDialog(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	req := p.request(sip.INVITE, "idle", "", sip.GenerateBranch(), 42)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody([]byte(fmt.Sprintf("v=0\r\na=setup:actpass\r\nm=video %d TCP/RTP/AVP 96\r\n", listener.Addr().(*net.TCPAddr).Port)))
	p.send(t, req)
	p.expect(t, sip.INVITE, 100)
	res := p.expect(t, sip.INVITE, 200)
	local, _ := res.To().Params.Get("tag")
	ack := p.request(sip.ACK, "idle", local, sip.GenerateBranch(), 42)
	p.send(t, ack)
	if err := listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	id, err := requestID(ack, p.manager.targets[0])
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for p.manager.dialogs.matchesChannel(id, "") {
		if time.Now().After(deadline) {
			t.Fatal("closed TCP receiver retained a dialog without new camera frames")
		}
		time.Sleep(time.Millisecond)
	}
	p.send(t, p.request(sip.BYE, "idle", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 481)
}

func TestKeepaliveMappingOnWire(t *testing.T) {
	p := startPlatform(t, 1)
	for _, method := range []sip.RequestMethod{sip.REGISTER, sip.MESSAGE} {
		req := p.read(t).(*sip.Request)
		if req.Method != method {
			t.Fatalf("got %s, want %s", req.Method, method)
		}
		res := sip.NewResponseFromRequest(req, 200, "OK", nil)
		port := "45678"
		if method == sip.MESSAGE {
			port = "45679"
		}
		res.Via().Params.Add("received", "192.0.2.30")
		res.Via().Params.Add("rport", port)
		p.send(t, res)
	}
	target := p.manager.targets[0]
	uri := sip.Uri{Scheme: "sip", Host: "192.0.2.30", Port: 45679}
	deadline := time.Now().Add(time.Second)
	for {
		if contact, mode := target.dialogContact(uri); mode == "keepalive" && contact == "sip:aor@192.0.2.30:45679" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("new mapping ignored after successful keepalive")
		}
		time.Sleep(time.Millisecond)
	}
	uri.Port = 45678
	if _, mode := target.dialogContact(uri); mode != "register" {
		t.Fatal("lost REGISTER mapping")
	}
	uri.Port = 45680
	if contact, mode := target.dialogContact(uri); contact != target.contactURI() || mode != "configured" {
		t.Fatal("unrelated port used a mapped contact")
	}
}

func TestAckImmediatelyFollowedByByeOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	remote := listenUDPAt(t, 0)
	defer remote.Close()
	const calls = 32
	for i := range calls {
		tag, branch := strconv.Itoa(i), sip.GenerateBranch()
		p.invite(t, tag, branch, remote)
		local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
		if i%2 == 0 {
			branch = sip.GenerateBranch()
		}
		ack := p.request(sip.ACK, tag, local, branch, 42)
		bye := p.request(sip.BYE, tag, local, sip.GenerateBranch(), 43)
		p.send(t, ack)
		p.send(t, ack)
		p.send(t, bye)
		p.expect(t, sip.BYE, 200)
	}
	snapshot := p.manager.Snapshot()
	target := snapshot.Sources[0].Targets[0]
	if snapshot.ReceivedACKs != 2*calls || target.Confirmed != calls || target.Sessions+target.PendingACKs != 0 || len(snapshot.Playbacks) != calls {
		t.Fatalf("received %d ACKs, target %+v", snapshot.ReceivedACKs, target)
	}
	for _, call := range snapshot.Playbacks {
		if call.ACKMS == nil || call.ClosedMS == nil || *call.ACKMS > *call.ClosedMS || call.Reason != "bye" {
			t.Fatalf("BYE overtook ACK: %+v", call)
		}
	}
}

func TestDialogAckExpiryAndByeOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	remote := listenUDPAt(t, 0)
	defer remote.Close()
	branches := []string{sip.GenerateBranch(), sip.GenerateBranch(), sip.GenerateBranch()}
	var tags []string
	for i, branch := range branches {
		remoteTag := strconv.Itoa(i)
		p.invite(t, remoteTag, branch, remote)
		res := p.expect(t, sip.INVITE, 200)
		if !strings.Contains(string(res.Body()), "a=sendonly") || res.Contact().Address.User != "aor" {
			t.Fatal("bad SDP direction or Contact")
		}
		local, _ := res.To().Params.Get("tag")
		tags = append(tags, local)
		seq := uint32(42)
		if i == 2 {
			seq++ // wrong ACK must leave this dialog subject to expiry
		}
		if i != 1 {
			branch = sip.GenerateBranch()
		}
		p.send(t, p.request(sip.ACK, remoteTag, local, branch, seq))
	}
	p.send(t, p.request(sip.CANCEL, "0", "", branches[0], 42))
	p.expect(t, sip.CANCEL, 481)
	for _, bye := range []*sip.Request{
		p.request(sip.BYE, "0", tags[1], sip.GenerateBranch(), 43),
		p.request(sip.BYE, "0", tags[0], sip.GenerateBranch(), 42),
		p.request(sip.BYE, "unknown", tags[0], sip.GenerateBranch(), 43),
	} {
		p.send(t, bye)
		p.expect(t, sip.BYE, 481)
	}
	time.Sleep(2 * p.manager.ackTimeout)
	snapshot := p.manager.Snapshot()
	stats := snapshot.Sources[0].Targets[0]
	if snapshot.ReceivedACKs != 3 || snapshot.Playbacks[0].ACKDatagrams != 1 || snapshot.Playbacks[0].ACKMS != nil {
		t.Fatalf("wrong-sequence ACK diagnostics: %+v", snapshot.Playbacks[0])
	}
	if stats.Invites != 3 || stats.Accepted != 3 || stats.Confirmed != 2 || stats.ACKTimeouts != 1 || stats.PendingACKs != 0 || stats.Sessions != 2 {
		t.Fatalf("unexpected INVITE/ACK counts: %+v", stats)
	}
	p.send(t, p.request(sip.BYE, "2", tags[2], sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 481)
	p.send(t, p.request(sip.BYE, "0", tags[0], sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	publishTestKeyframe(t, p.fanout)
	assertPSRTP(t, remote, 100000011)
	p.send(t, p.request(sip.BYE, "1", tags[1], sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	p.send(t, p.request(sip.BYE, "1", tags[1], sip.GenerateBranch(), 44))
	p.expect(t, sip.BYE, 481)
}

func TestMissingAckRetransmitsAndReleasesSession(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*sip.T1)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "no-ack", sip.GenerateBranch(), receiver)
	first := p.expect(t, sip.INVITE, 200)
	if got := p.manager.Snapshot().Sources[0].Targets[0]; got.Sessions != 0 || got.PendingACKs != 1 {
		t.Fatalf("pending INVITE hidden or counted as confirmed: %+v", got)
	}
	local, _ := first.To().Params.Get("tag")
	retry := p.expect(t, sip.INVITE, 200)
	if retry.To().Value() != first.To().Value() || *retry.CSeq() != *first.CSeq() || string(retry.Body()) != string(first.Body()) {
		t.Fatal("2xx retransmission changed the dialog or SDP")
	}
	deadline := time.Now().Add(3 * sip.T1)
	for {
		p.manager.allocator.mu.Lock()
		open := len(p.manager.allocator.allocated)
		p.manager.allocator.mu.Unlock()
		if open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unacknowledged dialog retained the RTP port")
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.send(t, p.request(sip.BYE, "no-ack", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 481)
	row := p.manager.Snapshot().Playbacks[0]
	if row.Stage != "closed" || row.Reason != "ack_timeout" || row.ACKMS != nil || row.ClosedMS == nil || row.ACKDatagrams != 0 || row.ResponseRetries != 1 {
		t.Fatalf("unexpected timeout timeline: %+v", row)
	}
}

func TestInviteRoutingAndMediaRejectionsOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	wrong := p.request(sip.INVITE, "wrong", "", sip.GenerateBranch(), 42)
	wrong.Recipient.User = "unknown"
	p.send(t, wrong)
	p.expect(t, sip.INVITE, 404)
	if s := p.manager.Snapshot(); s.UnmatchedInvites != 1 || s.Sources[0].Targets[0].Invites != 0 {
		t.Fatalf("unmatched request attributed to target: %+v", s)
	}
	for i, tc := range []struct{ cause, sdp string }{
		{"sdp", "v=0\r\n"},
		{"media_ip", "v=0\r\nc=IN IP4 192.0.2.5\r\nm=video 30000 RTP/AVP 96\r\n"},
	} {
		invite := p.request(sip.INVITE, tc.cause, "", sip.GenerateBranch(), 42)
		invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
		invite.SetBody([]byte(tc.sdp))
		p.send(t, invite)
		p.expect(t, sip.INVITE, 100)
		p.expect(t, sip.INVITE, 400)
		got := p.manager.Snapshot().Sources[0].Targets[0]
		if got.LastRejection != tc.cause || got.LastRejectUnix == 0 || got.Invites != uint64(i+1) || got.Rejected != got.Invites || got.Accepted != 0 || p.fanout.Active() {
			t.Fatalf("unexpected rejection: %+v", got)
		}
		rows := p.manager.Snapshot().Playbacks
		if len(rows) != i+2 || rows[0].Reason != tc.cause || rows[0].SIPStatus != 400 || rows[0].Stage != "rejected" || rows[i+1].SIPStatus != 404 {
			t.Fatalf("unexpected rejection timeline: %+v", rows)
		}
	}
	p.cancel()
	p.register(t)
}

func TestCancelOnlyMatchingPendingInviteOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	remote := listenUDPAt(t, 0)
	defer remote.Close()
	branch := sip.GenerateBranch()
	cancel := p.request(sip.CANCEL, "from", "", branch, 42)
	var cancelTag string
	func() {
		// Hold the handler between Trying and the final response.
		p.manager.allocator.mu.Lock()
		defer p.manager.allocator.mu.Unlock()
		p.invite(t, "from", branch, remote)
		wrongCall := p.request(sip.CANCEL, "from", "", branch, 42)
		wrongCall.RemoveHeader("Call-ID")
		wrongCall.AppendHeader(sip.NewHeader("Call-ID", "different"))
		wrongURI := p.request(sip.CANCEL, "from", "", branch, 42)
		wrongURI.Recipient.User = "device"
		wrongVia := p.request(sip.CANCEL, "from", "", branch, 42)
		wrongVia.RemoveHeader("Via")
		wrongVia.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP 127.0.0.1:5060;branch="+branch+";rport"))
		for _, req := range []*sip.Request{
			wrongCall,
			wrongURI,
			wrongVia,
			p.request(sip.CANCEL, "from", "", branch, 41),
			p.request(sip.CANCEL, "other", "", branch, 42),
			p.request(sip.CANCEL, "from", "other", branch, 42),
			p.request(sip.CANCEL, "from", "", sip.GenerateBranch(), 42),
		} {
			p.send(t, req)
			p.expect(t, sip.CANCEL, 481)
		}
		p.send(t, cancel)
		answer := p.expect(t, sip.CANCEL, 200)
		cancelTag, _ = answer.To().Params.Get("tag")
		p.send(t, cancel)
		replay := p.expect(t, sip.CANCEL, 200)
		if tag, _ := replay.To().Params.Get("tag"); cancelTag == "" || tag != cancelTag {
			t.Fatal("CANCEL retransmission changed the local tag")
		}
	}()
	answer := p.expect(t, sip.INVITE, 487)
	if tag, _ := answer.To().Params.Get("tag"); tag != cancelTag {
		t.Fatal("CANCEL and terminated INVITE returned different local tags")
	}
	p.send(t, p.request(sip.ACK, "from", cancelTag, branch, 42))
	p.send(t, cancel)
	replay := p.expect(t, sip.CANCEL, 200)
	if tag, _ := replay.To().Params.Get("tag"); tag != cancelTag {
		t.Fatal("CANCEL retransmission after final INVITE ACK changed the local tag")
	}
	p.manager.allocator.mu.Lock()
	ports := len(p.manager.allocator.allocated)
	p.manager.allocator.mu.Unlock()
	rows := p.manager.Snapshot().Playbacks
	if ports != 0 || p.fanout.Active() {
		t.Fatal("canceled INVITE retained media resources")
	}
	if len(rows) != 1 || rows[0].SIPStatus != 487 || rows[0].Reason != "cancelled" || rows[0].AnswerMS != nil {
		t.Fatalf("incorrect timeline for a cancelled INVITE: %+v", rows)
	}
	p.cancel()
	p.register(t)
}

func TestInitialInviteAcceptsZeroCSeqOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	req := p.request(sip.INVITE, "zero", "", sip.GenerateBranch(), 0)
	req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
	p.send(t, req)
	p.expect(t, sip.INVITE, 100)
	answer := p.expect(t, sip.INVITE, 200)
	if answer.CSeq().SeqNo != 0 {
		t.Fatal("INVITE answer rewrote CSeq 0")
	}
	tag, _ := answer.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "zero", tag, sip.GenerateBranch(), 0))
	publishTestKeyframe(t, p.fanout)
	assertPSRTP(t, receiver, 100000011)
	p.send(t, p.request(sip.BYE, "zero", tag, sip.GenerateBranch(), 1))
	p.expect(t, sip.BYE, 200)
	if p.fanout.Active() || p.manager.Snapshot().Sources[0].Targets[0].Confirmed != 1 {
		t.Fatal("CSeq 0 did not establish and release exactly one dialog")
	}
	p.cancel()
	p.register(t)
}

func TestCatalogAndUnsupportedControlOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	for i, action := range []string{
		"", "<RecordCmd>Record</RecordCmd>", "<GuardCmd>SetGuard</GuardCmd>", "<AlarmCmd>ResetAlarm</AlarmCmd>",
		"<PTZCmd>" + makePTZCmd(0x81, 0, 0, 0) + "</PTZCmd>",
		"<PTZCmd>" + makePTZCmd(0x41, 0, 0, 0) + "</PTZCmd>",
		"<PTZCmd>" + makePTZCmd(0x44, 0, 0, 0) + "</PTZCmd>",
	} {
		query := "<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>device</DeviceID></Query>"
		if action != "" {
			query = "<Control><CmdType>DeviceControl</CmdType><SN>1</SN><DeviceID>channel</DeviceID>" + action + "</Control>"
		}
		req := p.request(sip.MESSAGE, "from", "", sip.GenerateBranch(), uint32(i+1))
		req.SetBody([]byte(query))
		p.send(t, req)
		// The MESSAGE result is independent of the transport-level 200.
		var result *sip.Request
		for range 2 {
			switch msg := p.read(t).(type) {
			case *sip.Response:
				if msg.StatusCode != 200 {
					t.Fatalf("unexpected MESSAGE receipt %d", msg.StatusCode)
				}
			case *sip.Request:
				result = msg
				p.send(t, sip.NewResponseFromRequest(msg, 200, "OK", nil))
			}
		}
		if result == nil || result.Method != sip.MESSAGE || result.From().Address.User != "aor" {
			t.Fatal("missing MESSAGE result from registration identity")
		}
		var body struct {
			CmdType, SN, DeviceID, Result, Info string
			Channel                             string `xml:"DeviceList>Item>DeviceID"`
		}
		if err := xml.Unmarshal(result.Body(), &body); err != nil || body.SN != "1" {
			t.Fatal("invalid response XML or SN")
		}
		if action == "" {
			if body.CmdType != "Catalog" || body.DeviceID != "device" || body.Channel != "channel" {
				t.Fatal("wrong Catalog identifiers")
			}
		} else if body.Result != "ERROR" || body.Info != "UNSUPPORTED_CONTROL" || body.DeviceID != "channel" || len(p.commands) != 0 {
			t.Fatalf("unsupported command %d did not produce a safe error", i)
		}
	}
}

func TestDeviceControlRejectsAmbiguousXMLOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	const prefix = "<Control><CmdType>DeviceControl</CmdType><SN>1</SN><DeviceID>channel</DeviceID>"
	move := "<PTZCmd>" + makePTZCmd(0x01, 50, 0, 0) + "</PTZCmd>"
	for i, tc := range []struct{ name, body string }{
		{"two actions", prefix + "<PTZCmd>" + makePTZCmd(0x81, 0, 0, 0) + "</PTZCmd>" + move + "</Control>"},
		{"nested action", prefix + "<PTZCmd><PresetCmd>1</PresetCmd>" + makePTZCmd(0x01, 50, 0, 0) + "</PTZCmd></Control>"},
		{"duplicate device", prefix + "<DeviceID>channel</DeviceID>" + move + "</Control>"},
		{"duplicate info", prefix + "<Info/><Info/>" + move + "</Control>"},
		{"duplicate priority", prefix + "<Info><ControlPriority>1</ControlPriority><ControlPriority>2</ControlPriority></Info>" + move + "</Control>"},
		{"namespaced action", prefix + `<x:PTZCmd xmlns:x="urn:unrelated">` + makePTZCmd(0x01, 50, 0, 0) + "</x:PTZCmd></Control>"},
		{"two documents", prefix + move + "</Control>" + prefix + "<PresetCmd>1</PresetCmd></Control>"},
		{"extra text", prefix + move + "</Control>garbage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := p.request(sip.MESSAGE, "from", "", sip.GenerateBranch(), uint32(i+1))
			req.SetBody([]byte(tc.body))
			p.send(t, req)
			p.expect(t, sip.MESSAGE, 400)
		})
	}
	p.cancel()
	p.register(t)
	if len(p.commands) != 0 {
		t.Fatal("malformed DeviceControl reached the camera")
	}
}

func TestShutdownDrainsInviteBeforeReleasingListenerAndMedia(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	remote := listenUDPAt(t, 0)
	defer remote.Close()
	m := p.manager
	func() {
		m.allocator.mu.Lock()
		defer m.allocator.mu.Unlock()
		p.invite(t, "shutdown", sip.GenerateBranch(), remote)
		p.cancel()
		deadline := time.Now().Add(time.Second)
		for {
			m.mu.Lock()
			stopping := m.stopping
			m.mu.Unlock()
			if stopping {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("manager did not stop admitting requests")
			}
			time.Sleep(time.Millisecond)
		}
		if m.acceptRequest() {
			m.requestWG.Done()
			t.Fatal("new handler entered after shutdown began")
		}
		if m.controller("camera") == nil {
			t.Fatal("camera controller closed before pending INVITE finished")
		}
	}()
	p.expect(t, sip.INVITE, 200)
	unregister := p.read(t).(*sip.Request)
	if unregister.Method != sip.REGISTER || headerValue(unregister, "Expires") != "0" || unregister.CSeq().SeqNo != 2 || unregister.Contact().Address.User != "aor" {
		t.Fatal("expected deregistration of the active binding during shutdown")
	}
	challenge := sip.NewResponseFromRequest(unregister, 401, "Unauthorized", nil)
	challenge.AppendHeader(sip.NewHeader("WWW-Authenticate", `Digest realm="domain", nonce="nonce", qop="auth"`))
	p.send(t, challenge)
	retry := p.read(t).(*sip.Request)
	if retry.CallID().Value() != unregister.CallID().Value() || retry.CSeq().SeqNo != 3 || headerValue(retry, "Authorization") == "" || headerValue(retry, "Expires") != "0" {
		t.Fatal("Digest retry changed or renewed the deregistered binding")
	}
	p.send(t, sip.NewResponseFromRequest(retry, 200, "OK", nil))
	select {
	case <-p.done:
	case <-time.After(time.Second):
		t.Fatal("manager did not finish shutdown")
	}
	if m.controller("camera") != nil || len(m.allocator.allocated) != 0 || len(m.dialogs.entries) != 0 || len(m.dialogs.pending) != 0 {
		t.Fatal("manager retained camera, media or dialog state")
	}
	rebound := listenUDPAt(t, p.gateway.Port)
	rebound.Close()
}
