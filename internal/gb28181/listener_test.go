package gb28181

import (
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
)

func TestSIPListenerRotatingSourcePorts(t *testing.T) {
	p := startPlatform(t, 60)
	register := p.read(t).(*sip.Request)
	// A registrar can also send its responses from a different port.
	other := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: p.gateway}
	defer other.Close()
	other.send(t, sip.NewResponseFromRequest(register, 200, "OK", nil))
	waitScheduledTargetState(t, p.manager, "registered")
	for i := range 16 {
		peer := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: p.gateway}
		defer peer.Close()
		// Via advertises the original port. An empty rport selects the sender.
		req := p.request(sip.OPTIONS, "rotate", "", sip.GenerateBranch(), uint32(i+1))
		peer.send(t, req)
		res := peer.expect(t, sip.OPTIONS, 200)
		port, _ := res.Via().Params.Get("rport")
		received, _ := res.Via().Params.Get("received")
		if port != strconv.Itoa(peer.LocalAddr().(*net.UDPAddr).Port) || received != "127.0.0.1" {
			t.Fatalf("incorrect received address for port %d", i)
		}
		peer.send(t, req)
		if peer.expect(t, sip.OPTIONS, 200).String() != res.String() {
			t.Fatal("retransmission changed the original response")
		}
	}
	if n := p.manager.ua.TransportLayer().Pool("udp").Size(); n != 1 {
		t.Fatalf("expected only the local UDP listener, found %d addresses", n)
	}
	p.cancel()
	end := p.read(t).(*sip.Request)
	other.send(t, sip.NewResponseFromRequest(end, 200, "OK", nil))
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown stalled after deregistration")
	}
	if n := p.manager.ua.TransportLayer().Pool("udp").Size(); n != 0 {
		t.Fatalf("retained %d UDP addresses after shutdown", n)
	}
}

func TestSIPListenerViaReturnPort(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	peer := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: p.gateway}
	defer peer.Close()
	// Without rport use the actual source IP and the top Via port.
	req := p.request(sip.OPTIONS, "via", "", sip.GenerateBranch(), 1)
	req.Via().Params.Remove("rport")
	req.Via().Host = "192.0.2.1"
	req.ReplaceHeader(req.Via())
	peer.send(t, req)
	first := p.expect(t, sip.OPTIONS, 200)
	if received, _ := first.Via().Params.Get("received"); received != "127.0.0.1" {
		t.Error("Via omitted the actual source IP")
	}
	peer.send(t, req)
	if p.expect(t, sip.OPTIONS, 200).String() != first.String() {
		t.Fatal("Via-routed retransmission changed the response")
	}
	bad := p.request(sip.OPTIONS, "bad", "", sip.GenerateBranch(), 2)
	bad.RemoveHeader("CSeq")
	peer.send(t, bad)
	if res, ok := peer.read(t).(*sip.Response); !ok || res.StatusCode != 400 {
		t.Fatal("missing stateless 400 for request without CSeq")
	}
	badAck := p.request(sip.ACK, "bad-ack", "", sip.GenerateBranch(), 3)
	badAck.RemoveHeader("CSeq")
	peer.send(t, badAck)
	// An ACK must not receive a response, including a stateless error.
	next := p.request(sip.OPTIONS, "mixed", "", sip.GenerateBranch(), 4)
	next.Via().Params.Remove("rport")
	next.Via().Params.Add("Rport", "")
	next.ReplaceHeader(next.Via())
	peer.send(t, next)
	res, ok := peer.read(t).(*sip.Response)
	if !ok || res.StatusCode != 200 || res.CSeq() == nil || res.CSeq().MethodName != sip.OPTIONS || res.CSeq().SeqNo != 4 {
		t.Fatal("unexpected response before the next valid request")
	}
	p.cancel()
	p.register(t)
}

func TestSIPListenerViaDialogAndCancel(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	peer := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: p.gateway}
	defer peer.Close()
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	branch := sip.GenerateBranch()
	send := func(method sip.RequestMethod, tag string, seq uint32) {
		req := p.request(method, "appliance", tag, branch, seq)
		req.Via().Params.Remove("rport")
		req.ReplaceHeader(req.Via())
		if method == sip.INVITE {
			req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
			req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
		}
		peer.send(t, req)
	}
	send(sip.INVITE, "", 42)
	p.expect(t, sip.INVITE, 100)
	res := p.expect(t, sip.INVITE, 200)
	if got := p.manager.Snapshot().Playbacks[0].ResponseRoute; got != "via" {
		t.Errorf("response route = %q, want via", got)
	}
	tag, _ := res.To().Params.Get("tag")
	send(sip.ACK, tag, 42)
	publishTestKeyframe(t, p.fanout)
	assertPSRTP(t, receiver, 100000011)
	branch = sip.GenerateBranch()
	send(sip.BYE, tag, 43)
	p.expect(t, sip.BYE, 200)
	branch = sip.GenerateBranch()
	func() {
		p.manager.allocator.mu.Lock()
		defer p.manager.allocator.mu.Unlock()
		send(sip.INVITE, "", 44)
		p.expect(t, sip.INVITE, 100)
		send(sip.CANCEL, "", 44)
		p.expect(t, sip.CANCEL, 200)
	}()
	terminal := p.expect(t, sip.INVITE, 487)
	tag, _ = terminal.To().Params.Get("tag")
	send(sip.ACK, tag, 44)
	p.cancel()
	p.register(t)
}
