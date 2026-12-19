package gb28181

import (
	"bytes"
	"net"

	"github.com/emiago/sipgo/sip"
)

type sipListener struct {
	net.PacketConn
	manager *Manager
	ready   chan struct{}
}

func (l *sipListener) ReadFrom(buf []byte) (int, net.Addr, error) {
	// ServeUDP puts the listener in sipgo's connection pool before its first
	// read. Starting workers then avoids opening a second socket on this port.
	if l.ready != nil {
		close(l.ready)
		l.ready = nil
	}
	for {
		n, peer, err := l.PacketConn.ReadFrom(buf)
		if err != nil || n < 7 || !bytes.EqualFold(buf[:7], []byte("CANCEL ")) {
			return n, peer, err
		}
		// sipgo v1.7.5 consumes CANCEL by Via branch/sent-by alone and
		// automatically generates 487 before OnCancel can validate identity.
		// Match it here and let the INVITE handler send its own final response.
		if l.manager.acceptRequest() {
			l.handleCancel(buf[:n], peer)
			l.manager.requestWG.Done()
		}
	}
}

func (l *sipListener) handleCancel(data []byte, peer net.Addr) {
	msg, err := sip.ParseMessage(data)
	req, ok := msg.(*sip.Request)
	if err != nil || !ok {
		l.manager.log("discarded malformed SIP CANCEL")
		return
	}
	req.SetSource(peer.String())
	req.SetTransport("UDP")
	status, reason := 481, "Call/Transaction Does Not Exist"
	if req.CSeq() == nil || req.CSeq().MethodName != sip.CANCEL || req.Via() == nil {
		status, reason = 400, "Bad Request"
	} else if l.manager.dialogs.cancel(req, l.manager.findTarget(req, "")) {
		status, reason = 200, "OK"
	}
	response := sip.NewResponseFromRequest(req, status, reason, nil)
	if _, err := l.WriteTo([]byte(response.String()), peer); err != nil {
		l.manager.log("send CANCEL response failed", "error", err)
	}
}
