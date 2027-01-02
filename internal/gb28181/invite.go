package gb28181

import (
	"net"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
)

func (m *Manager) onInvite(req *sip.Request, tx sip.ServerTransaction) {
	started := time.Now()
	if !sipRequestAllowed(req) {
		m.playbacks.begin(nil, started).end(413, "oversized")
		m.oversizedInvites.Add(1)
		m.respond(tx, sip.NewResponseFromRequest(req, 413, "Request Entity Too Large", nil))
		return
	}
	target := m.findTarget(req, "")
	call := m.playbacks.begin(target, started)
	if target == nil {
		call.end(404, "unmatched")
		m.unmatchedInvites.Add(1)
		m.log("INVITE target mismatch",
			"source_ip", sipSourceIP(req),
			"request_user", safeSIPIdentifier(req.Recipient.User),
			"from_user", safeSIPIdentifier(sipFromUser(req)),
			"to_user", safeSIPIdentifier(sipToUser(req)),
			"call_id", safeSIPIdentifier(sipCallID(req)),
		)
		m.respond(tx, sip.NewResponseFromRequest(req, 404, "Target Not Found", nil))
		return
	}
	target.invites.Add(1)
	reject := func(code int, reason string) {
		call.end(code, reason)
		target.rejectInvite(reason)
	}
	channelID, ok := target.requestChannel(req)
	if !ok {
		reject(400, "conflicting_channel")
		m.respond(tx, sip.NewResponseFromRequest(req, 400, "Conflicting channel identities", nil))
		return
	}
	invite, err := inviteIdentity(req, target)
	if err != nil || req.Method != sip.INVITE || req.From().Address.User == "" {
		reject(400, "identity")
		m.respond(tx, sip.NewResponseFromRequest(req, 400, "Invalid INVITE identity", nil))
		return
	}
	if _, tagged := headerParam(req.To().Params, "tag"); tagged {
		reject(481, "unknown_dialog")
		m.respond(tx, sip.NewResponseFromRequest(req, 481, "Call/Transaction Does Not Exist", nil))
		return
	}
	if policy := target.playbackPolicy.Load(); policy != nil && policy.PlaybackPaused {
		reject(480, "playback_paused")
		m.respond(tx, sip.NewResponseFromRequest(req, 480, "Temporarily Unavailable", nil))
		return
	}
	if !m.dialogs.begin(invite) {
		reject(491, "pending")
		m.respond(tx, sip.NewResponseFromRequest(req, 491, "Request Pending", nil))
		return
	}
	m.respond(tx, sip.NewResponseFromRequest(req, 100, "Trying", nil))
	terminated := func() {
		response := sip.NewResponseFromRequest(req, 487, "Request Terminated", nil)
		response.To().Params.Add("tag", invite.cancelTag)
		m.respond(tx, response)
	}
	fail := func(status int, reason, cause string) {
		if !m.dialogs.finish(invite, nil) {
			reject(487, "cancelled")
			terminated()
			return
		}
		reject(status, cause)
		m.respond(tx, sip.NewResponseFromRequest(req, status, reason, nil))
	}
	peer, _, _ := net.SplitHostPort(req.Source())
	offer, err := ParseOffer(req.Body(), peer)
	if err != nil {
		fail(400, "Bad SDP", "sdp")
		m.log("rejected INVITE with invalid SDP", "target", target.cfg.ID, "error", err)
		return
	}
	call.sdp(offer.TCP)
	if !target.acceptsMedia(net.ParseIP(offer.RemoteIP)) {
		fail(400, "Bad SDP", "media_ip")
		m.log("rejected INVITE outside media_ips", "target", target.cfg.ID, "media_ip", offer.RemoteIP)
		return
	}
	session, answer, err := newChannelOutputSession(target.ctx, invite.id.callID, target, channelID, offer, m.allocator, m.cfg.RTPListenIP, m.advertisedIP(), m.logger)
	if err != nil {
		fail(503, "RTP Unavailable", "rtp_unavailable")
		m.log("open RTP session failed", "target", target.cfg.ID, "error", err)
		return
	}
	session.playback = call
	response := sip.NewSDPResponseFromRequest(req, answer)
	contact, mode := target.dialogContact(req.Recipient)
	response.AppendHeader(sip.NewHeader("Contact", "<"+contact+">"))
	localTag, _ := headerParam(response.To().Params, "tag")
	entry := &dialogEntry{
		id: dialogID{inviteID: invite.id, localTag: localTag}, inviteCSeq: invite.sequence,
		acked: make(chan struct{}), session: session,
	}
	session.onClose = func() { m.dialogs.remove(entry, false) }
	if !m.dialogs.finish(invite, entry) {
		reject(487, "cancelled")
		session.close()
		terminated()
		return
	}
	route := playbackRoute(channelID, target.routeStatus.Load().filter, target.channels)
	call.answer(session.currentInput().QueueMonitor(), route, mode, response.Destination() == req.MessageData.Source())
	ackBaseline := m.receivedACKs.Load()
	if err := tx.Respond(response); err != nil {
		reject(0, "response_failed")
		session.close()
		m.log("send INVITE response failed", "target", target.cfg.ID, "error", err)
		return
	}
	target.accepted.Add(1)
	if offer.TCP {
		m.mediaWG.Go(func() { session.runTCP(entry.acked, m.cfg.RTPListenIP) })
	} else {
		m.mediaWG.Go(func() { session.runUDP(entry.acked) })
	}
	m.mediaWG.Go(func() { m.waitForAck(tx, response, entry, ackBaseline) })
	m.log("GB28181 INVITE accepted", "target", target.cfg.ID, "call_id", safeSIPIdentifier(invite.id.callID), "tcp", offer.TCP)
}

func (m *Manager) waitForAck(tx sip.ServerTransaction, response *sip.Response, entry *dialogEntry, ackBaseline uint64) {
	deadline := time.NewTimer(m.ackTimeout)
	defer deadline.Stop()
	interval := sip.T1
	retry := time.NewTimer(interval)
	defer retry.Stop()
	acks := tx.Acks()
	// Also cover ACKs delivered directly by the sipgo transaction.
	for {
		select {
		case <-entry.session.ctx.Done():
			return
		case <-entry.acked:
			m.log("SIP INVITE ACK matched", "target", entry.id.target.cfg.ID, "call_id", safeSIPIdentifier(entry.id.callID), "cseq", entry.inviteCSeq)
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
			entry.session.playback.retryAnswer()
			m.respond(tx, response)
			interval = min(interval*2, sip.T2)
			retry.Reset(interval)
		case <-deadline.C:
			if m.dialogs.remove(entry, true) {
				entry.session.playback.ackTimeout(m.receivedACKs.Load() - ackBaseline)
				entry.id.target.ackTimeouts.Add(1)
				entry.session.closeWithReason("ack_timeout")
				m.log("INVITE ACK timeout, released media session", "target", entry.id.target.cfg.ID, "call_id", safeSIPIdentifier(entry.id.callID))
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
	entry.session.closeWithReason("bye")
	m.respond(tx, sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func (m *Manager) onAck(req *sip.Request, _ sip.ServerTransaction) {
	if !m.confirmAck(req) {
		m.log("ignored ACK outside active dialog")
	}
}

func (m *Manager) confirmAck(req *sip.Request) bool {
	target := m.findTarget(req, "")
	return target != nil && m.dialogs.Ack(req, target) == nil
}

func sipSourceIP(req *sip.Request) string {
	host, _, err := net.SplitHostPort(req.Source())
	if err != nil {
		return ""
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return ""
	}
	return ip.String()
}

func sipFromUser(req *sip.Request) string {
	if from := req.From(); from != nil {
		return from.Address.User
	}
	return ""
}

func sipToUser(req *sip.Request) string {
	if to := req.To(); to != nil {
		return to.Address.User
	}
	return ""
}

func sipCallID(req *sip.Request) string {
	if callID := req.CallID(); callID != nil {
		return callID.Value()
	}
	return ""
}

// Keep untrusted SIP identifiers printable and bounded. Only identity fields
// are logged, never complete headers, credentials, or SDP bodies.
func safeSIPIdentifier(value string) string {
	const maxLength = 128
	var safe strings.Builder
	for _, char := range value {
		if safe.Len() >= maxLength {
			break
		}
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("._-@", char) {
			safe.WriteRune(char)
		} else {
			safe.WriteByte('_')
		}
	}
	return safe.String()
}
