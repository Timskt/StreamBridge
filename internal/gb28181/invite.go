package gb28181

import (
	"net"
	"time"

	"github.com/emiago/sipgo/sip"
)

func (m *Manager) onInvite(req *sip.Request, tx sip.ServerTransaction) {
	if !sipRequestAllowed(req) {
		m.respond(tx, sip.NewResponseFromRequest(req, 413, "Request Entity Too Large", nil))
		return
	}
	target := m.findTarget(req, "")
	if target == nil {
		m.respond(tx, sip.NewResponseFromRequest(req, 404, "Target Not Found", nil))
		return
	}
	invite, err := inviteIdentity(req, target)
	if err != nil || req.Method != sip.INVITE || req.From().Address.User == "" {
		m.respond(tx, sip.NewResponseFromRequest(req, 400, "Invalid INVITE identity", nil))
		return
	}
	if _, tagged := headerParam(req.To().Params, "tag"); tagged {
		m.respond(tx, sip.NewResponseFromRequest(req, 481, "Call/Transaction Does Not Exist", nil))
		return
	}
	if !m.dialogs.begin(invite) {
		m.respond(tx, sip.NewResponseFromRequest(req, 491, "Request Pending", nil))
		return
	}
	m.respond(tx, sip.NewResponseFromRequest(req, 100, "Trying", nil))
	fail := func(status int, reason string) {
		if !m.dialogs.finish(invite, nil) {
			status, reason = 487, "Request Terminated"
		}
		m.respond(tx, sip.NewResponseFromRequest(req, status, reason, nil))
	}
	peer, _, _ := net.SplitHostPort(req.Source())
	offer, err := ParseOffer(req.Body(), peer)
	if err != nil || !target.acceptsMedia(net.ParseIP(offer.RemoteIP)) {
		fail(400, "Bad SDP")
		m.log("rejected INVITE with invalid SDP or media address", "target", target.cfg.ID, "error", err)
		return
	}
	session, answer, err := newOutputSession(target.ctx, invite.id.callID, target, offer, m.allocator, m.cfg.RTPListenIP, m.advertisedIP(), m.logger)
	if err != nil {
		fail(503, "RTP Unavailable")
		m.log("open RTP session failed", "target", target.cfg.ID, "error", err)
		return
	}
	response := sip.NewSDPResponseFromRequest(req, answer)
	response.AppendHeader(sip.NewHeader("Contact", "<"+target.dialogContactURI(req.Recipient)+">"))
	localTag, _ := headerParam(response.To().Params, "tag")
	entry := &dialogEntry{
		id: dialogID{inviteID: invite.id, localTag: localTag}, inviteCSeq: invite.sequence,
		acked: make(chan struct{}), session: session,
	}
	session.onClose = func() { m.dialogs.remove(entry, false) }
	if !m.dialogs.finish(invite, entry) {
		session.close()
		m.respond(tx, sip.NewResponseFromRequest(req, 487, "Request Terminated", nil))
		return
	}
	if err := tx.Respond(response); err != nil {
		session.close()
		m.log("send INVITE response failed", "target", target.cfg.ID, "error", err)
		return
	}
	if offer.TCP {
		m.mediaWG.Go(func() { session.runTCP(entry.acked, m.cfg.RTPListenIP) })
	} else {
		m.mediaWG.Go(session.run)
	}
	m.mediaWG.Go(func() { m.waitForAck(tx, response, entry) })
	m.log("GB28181 media session started", "target", target.cfg.ID, "call_id", invite.id.callID)
}

func (m *Manager) waitForAck(tx sip.ServerTransaction, response *sip.Response, entry *dialogEntry) {
	deadline := time.NewTimer(m.ackTimeout)
	defer deadline.Stop()
	interval := sip.T1
	retry := time.NewTimer(interval)
	defer retry.Stop()
	acks := tx.Acks()
	// A 2xx ACK usually arrives as a new transaction. sipgo delivers ACKs
	// reusing the INVITE branch on the original transaction instead.
	for {
		select {
		case <-entry.session.ctx.Done():
			return
		case <-entry.acked:
			return
		case ack, ok := <-acks:
			if !ok {
				acks = nil
				continue
			}
			if ack != nil {
				m.onAck(ack, tx)
			}
		case <-retry.C:
			m.respond(tx, response)
			interval = min(interval*2, sip.T2)
			retry.Reset(interval)
		case <-deadline.C:
			if m.dialogs.remove(entry, true) {
				entry.session.close()
				m.log("INVITE ACK timeout, released media session", "target", entry.id.target.cfg.ID, "call_id", entry.id.callID)
			}
			return
		}
	}
}

func (m *Manager) onBye(req *sip.Request, tx sip.ServerTransaction) {
	entry, err := m.dialogs.Close(req, m.findTarget(req, ""))
	if err != nil {
		m.respond(tx, sip.NewResponseFromRequest(req, 481, "Call/Transaction Does Not Exist", nil))
		return
	}
	entry.session.close()
	m.respond(tx, sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func (m *Manager) onAck(req *sip.Request, _ sip.ServerTransaction) {
	if err := m.dialogs.Ack(req, m.findTarget(req, "")); err != nil {
		m.log("ignored ACK outside active dialog", "error", err)
	}
}
