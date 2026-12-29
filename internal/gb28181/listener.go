package gb28181

import (
	"bytes"
	"net"
	"time"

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
		if err != nil {
			return n, peer, err
		}
		data := buf[:n]
		ack := n >= 4 && bytes.EqualFold(data[:4], []byte("ACK "))
		if !ack && (n < 7 || !bytes.EqualFold(data[:7], []byte("CANCEL "))) {
			return n, peer, nil
		}
		if !l.manager.acceptRequest() {
			continue
		}
		consumed := true
		if ack {
			consumed = l.handleAck(data, peer)
		} else {
			// sipgo v1.7.5 automatically generates 487 before OnCancel can
			// validate the complete INVITE transaction identity.
			l.handleCancel(data, peer)
		}
		l.manager.requestWG.Done()
		if !consumed {
			return n, peer, nil
		}
	}
}

// sipgo dispatches each datagram in a separate goroutine. Confirm an
// accepted dialog before reading a following BYE, even if the ACK reuses
// the INVITE branch. ACKs for non-2xx responses belong to sipgo's transaction.
func (l *sipListener) handleAck(data []byte, peer net.Addr) bool {
	m := l.manager
	m.receivedACKs.Add(1)
	msg, err := sip.ParseMessage(data)
	req, ok := msg.(*sip.Request)
	if err != nil || !ok {
		return true
	}
	if _, err := sip.ServerTxKeyMake(req); err != nil {
		return false
	}
	req.SetSource(peer.String())
	req.SetTransport("UDP")
	return m.confirmAck(req)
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
	var tag string
	if req.CSeq() == nil || req.CSeq().MethodName != sip.CANCEL || req.Via() == nil {
		status, reason = 400, "Bad Request"
	} else if tag = l.manager.dialogs.cancel(req, l.manager.findTarget(req, ""), time.Now()); tag != "" {
		status, reason = 200, "OK"
	}
	response := sip.NewResponseFromRequest(req, status, reason, nil)
	if tag != "" {
		response.To().Params.Add("tag", tag)
	}
	if _, err := l.WriteTo([]byte(response.String()), peer); err != nil {
		l.manager.log("send CANCEL response failed", "error", err)
	}
}
