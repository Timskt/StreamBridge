package gb28181

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	"streambridge/internal/status"
)

func (m *Manager) registerLoop(ctx context.Context, target *targetState) {
	requested := target.cfg.RegisterExpires
	backoff := time.Second
	interval := time.Duration(target.cfg.KeepaliveSeconds) * time.Second
	var nextKeepalive time.Time
	var registeredUntil time.Time
	var unregisterUntil time.Time
	defer func() {
		if time.Now().Before(unregisterUntil) {
			m.unregister(ctx, target)
		}
		target.registration.Store(nil)
	}()
	for ctx.Err() == nil {
		expires, err := m.registerWithExpires(ctx, target, requested, &unregisterUntil)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			target.updateSignaling(func(s *status.GBSignaling) { s.RegistrationFailures++ })
			target.registration.Store(&registrationStatus{expires: registeredUntil, retrying: true})
			m.log("GB28181 registration failed", "target", target.cfg.ID, "error", err)
			if waitContext(ctx, backoff) != nil {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			nextKeepalive = time.Time{}
			continue
		}
		requested = expires
		registeredUntil = time.Now().Add(time.Duration(expires) * time.Second)
		unregisterUntil = registeredUntil
		target.updateSignaling(func(s *status.GBSignaling) { s.Registrations++ })
		target.registration.Store(&registrationStatus{expires: registeredUntil})
		backoff = time.Second
		renewAt := time.Now().Add(registrationRenewalDelay(expires))
		m.log("GB28181 target registered", "target", target.cfg.ID, "server", target.cfg.Server, "expires", expires)
		if nextKeepalive.IsZero() {
			nextKeepalive = time.Now().Add(interval)
		}
		// A slow MESSAGE transaction must never delay a scheduled REGISTER.
		for interval > 0 && nextKeepalive.Before(renewAt) {
			if waitContext(ctx, time.Until(nextKeepalive)) != nil {
				return
			}
			messageCtx, cancel := context.WithDeadline(ctx, renewAt)
			res, err := m.exchangeMessage(messageCtx, target, keepaliveXML(target.cfg))
			cancel()
			nextKeepalive = time.Now().Add(interval)
			if err != nil {
				if ctx.Err() == nil {
					target.updateSignaling(func(s *status.GBSignaling) { s.KeepaliveFailures++ })
					target.registration.Store(&registrationStatus{expires: registeredUntil, retrying: true})
					m.log("GB28181 keepalive failed", "target", target.cfg.ID, "error", err)
				}
				renewAt = time.Now()
				break
			}
			target.updateSignaling(func(s *status.GBSignaling) {
				s.Keepalives++
				s.LastKeepaliveUnix = time.Now().Unix()
			})
			// The registrar may observe a different NAT mapping before our
			// next renewal. Keep the registered binding valid in parallel.
			if addr := observedSIPAddress(res.Via()); addr.IsValid() {
				target.addressMu.Lock()
				target.keepaliveAddress = addr
				target.addressMu.Unlock()
			}
		}
		if waitContext(ctx, time.Until(renewAt)) != nil {
			return
		}
	}
}

func (m *Manager) unregister(ctx context.Context, target *targetState) {
	// The listener is still open while registration workers drain. Bound
	// cleanup to a single SIP retransmission interval per target, in parallel.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), sip.T1)
	defer cancel()
	if _, err := m.registerWithExpires(cleanup, target, 0, nil); err != nil {
		m.log("GB28181 unregister failed", "target", target.cfg.ID, "error", err)
		return
	}
	m.log("GB28181 target unregistered", "target", target.cfg.ID)
}

func (m *Manager) registerWithExpires(ctx context.Context, target *targetState, expires int, unregisterUntil *time.Time) (int, error) {
	target.registrationMu.Lock()
	defer target.registrationMu.Unlock()
	if err := target.refreshServerIPs(ctx); err != nil {
		return 0, err
	}
	recipient, err := target.recipient()
	if err != nil {
		return 0, err
	}
	recipient.User = ""
	if target.registrationCallID == "" {
		target.registrationCallID = sip.GenerateTagN(24) + "@streambridge"
	}
	aor := fmt.Sprintf("<sip:%s@%s>", target.registrationID(), target.cfg.Domain)
	for attempt := 0; ; attempt++ {
		req := sip.NewRequest(sip.REGISTER, recipient)
		req.SetTransport("UDP")
		req.AppendHeader(sip.NewHeader("To", aor))
		req.AppendHeader(sip.NewHeader("From", aor+";tag="+sip.GenerateTagN(16)))
		req.AppendHeader(sip.NewHeader("Contact", "<"+target.contactURI()+">"))
		req.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expires)))
		callID := sip.CallIDHeader(target.registrationCallID)
		req.AppendHeader(&callID)
		target.registrationCSeq++
		req.AppendHeader(&sip.CSeqHeader{SeqNo: target.registrationCSeq, MethodName: sip.REGISTER})
		if unregisterUntil != nil {
			// The registrar may apply REGISTER before we receive its reply.
			// Even an unacknowledged initial request needs cleanup on stop.
			until := time.Now().Add(time.Duration(expires) * time.Second)
			if until.After(*unregisterUntil) {
				*unregisterUntil = until
			}
		}
		res, err := m.doWithDigest(ctx, req, target)
		if err != nil {
			return 0, err
		}
		switch res.StatusCode {
		case 200:
			granted := grantedExpires(res, expires, req.Contact())
			if expires == 0 {
				if granted != 0 {
					return 0, fmt.Errorf("registrar kept the binding after unregister")
				}
				return 0, nil
			}
			if granted == 0 {
				return 0, fmt.Errorf("registrar granted a zero lifetime")
			}
			target.addressMu.Lock()
			target.observedAddress = observedSIPAddress(res.Via())
			target.keepaliveAddress = netip.AddrPort{}
			target.addressMu.Unlock()
			return granted, nil
		case 423:
			if expires == 0 {
				return 0, fmt.Errorf("unregister returned 423")
			}
			minimum, ok := expirySeconds(headerValue(res, "Min-Expires"))
			if attempt != 0 || !ok || minimum <= expires {
				return 0, fmt.Errorf("REGISTER returned 423 with invalid or repeated Min-Expires")
			}
			expires = minimum
		default:
			return 0, fmt.Errorf("REGISTER returned %d", res.StatusCode)
		}
	}
}

func observedSIPAddress(via *sip.ViaHeader) netip.AddrPort {
	if via == nil {
		return netip.AddrPort{}
	}
	received, _ := headerParam(via.Params, "received")
	ip, err := netip.ParseAddr(received)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() {
		return netip.AddrPort{}
	}
	rport, _ := headerParam(via.Params, "rport")
	port, err := strconv.ParseUint(rport, 10, 16)
	if err != nil || port == 0 {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(ip, uint16(port))
}

func registrationRenewalDelay(expires int) time.Duration {
	return time.Duration(expires) * time.Second * 2 / 3
}

func expirySeconds(value string) (int, bool) {
	seconds, err := strconv.ParseUint(value, 10, 32)
	return int(seconds), err == nil && int(seconds) >= 0
}

func grantedExpires(response *sip.Response, fallback int, own *sip.ContactHeader) int {
	// Contact overrides Expires for its own binding (RFC 3261, section 10.2.4).
	// Prefer an exact address, allowing a registrar to rewrite it for NAT.
	if n, ok := expirySeconds(headerValue(response, "Expires")); ok {
		fallback = n
	}
	if own == nil {
		return fallback
	}
	var sameUser, rewrittenExpiry int
	for _, raw := range response.GetHeaders("Contact") {
		var parsed sip.Response
		parsed.AppendHeader(raw)
		contact := parsed.Contact()
		if contact == nil || contact.Address.User != own.Address.User {
			continue
		}
		expires := fallback
		value, _ := headerParam(contact.Params, "expires")
		if n, ok := expirySeconds(value); ok {
			expires = n
		}
		if strings.EqualFold(contact.Address.Host, own.Address.Host) && contact.Address.Port == own.Address.Port {
			return expires
		}
		sameUser++
		rewrittenExpiry = expires
	}
	if sameUser == 1 {
		return rewrittenExpiry
	}
	return fallback
}

func (m *Manager) sendMessage(ctx context.Context, target *targetState, body []byte) error {
	_, err := m.exchangeMessage(ctx, target, body)
	return err
}

func (m *Manager) exchangeMessage(ctx context.Context, target *targetState, body []byte) (*sip.Response, error) {
	recipient, err := target.recipient()
	if err != nil {
		return nil, err
	}
	fromURI := fmt.Sprintf("<sip:%s@%s>", target.registrationID(), target.cfg.Domain)
	req := sip.NewRequest(sip.MESSAGE, recipient)
	req.SetTransport("UDP")
	req.AppendHeader(sip.NewHeader("To", "<sip:"+target.cfg.ServerID+"@"+target.cfg.Domain+">"))
	req.AppendHeader(sip.NewHeader("From", fromURI+";tag="+sip.GenerateTagN(16)))
	req.AppendHeader(sip.NewHeader("Content-Type", "Application/MANSCDP+xml"))
	req.SetBody(body)
	res, err := m.doWithDigest(ctx, req, target)
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 != 2 {
		return nil, fmt.Errorf("MESSAGE returned %d", res.StatusCode)
	}
	return res, nil
}

// A proxy can challenge the same request before the registrar sees it.
// Each role keeps its own nonce count only for this one exchange.
type sipDigestState struct {
	challenge *digest.Challenge
	cnonce    string
	count     int
	refreshed bool
}

func (s *sipDigestState) authorize(req *sip.Request, target *targetState, header string) error {
	if s.challenge == nil {
		return nil
	}
	s.count++
	opts := digest.Options{
		Method: req.Method.String(), URI: req.Recipient.String(),
		Username: target.cfg.Username, Password: target.cfg.Password,
		Count: s.count, Cnonce: s.cnonce,
		GetBody: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(req.Body())), nil },
	}
	cred, err := digest.Digest(s.challenge, opts)
	if err != nil {
		return fmt.Errorf("calculate SIP digest: %w", err)
	}
	s.cnonce = cred.Cnonce
	req.RemoveHeader(header)
	req.AppendHeader(sip.NewHeader(header, cred.String()))
	return nil
}

func (m *Manager) doWithDigest(ctx context.Context, req *sip.Request, target *targetState) (*sip.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var registrar, proxy sipDigestState
	for {
		res, err := m.exchange(ctx, req, target)
		if err != nil || (res.StatusCode != 401 && res.StatusCode != 407) {
			return res, err
		}
		state, name := &registrar, "WWW-Authenticate"
		if res.StatusCode == 407 {
			state, name = &proxy, "Proxy-Authenticate"
		}
		challenge, err := sipDigestChallenge(res.GetHeaders(name))
		if err != nil {
			return nil, fmt.Errorf("SIP %d challenge: %w", res.StatusCode, err)
		}
		// One challenge per role, plus at most one fresh nonce explicitly
		// marked stale in the same realm. Ordinary rejection ends the chain.
		if previous := state.challenge; previous != nil {
			if state.refreshed || !challenge.Stale || challenge.Realm != previous.Realm || challenge.Nonce == previous.Nonce {
				return res, nil
			}
		}
		*state = sipDigestState{challenge: challenge, refreshed: state.challenge != nil}
		retry := req.Clone()
		retry.RemoveHeader("Via")
		if err := registrar.authorize(retry, target, "Authorization"); err != nil {
			return nil, err
		}
		if err := proxy.authorize(retry, target, "Proxy-Authorization"); err != nil {
			return nil, err
		}
		retry.CSeq().SeqNo++
		if req.Method == sip.REGISTER {
			target.registrationCSeq = retry.CSeq().SeqNo
		}
		req = retry
	}
}

func (m *Manager) exchange(ctx context.Context, req *sip.Request, target *targetState) (*sip.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Pass the builder explicitly so sipgo propagates a header build error.
	// ClientRequestBuild preserves our REGISTER Call-ID and CSeq.
	res, err := m.client.Do(ctx, req, sipgo.ClientRequestBuild)
	if err != nil {
		return nil, err
	}
	if res == nil {
		// sipgo can finish a terminated client transaction without a response or error.
		return nil, fmt.Errorf("SIP %s transaction ended without a final response", req.Method)
	}
	host, _, err := net.SplitHostPort(res.Source())
	if err != nil || !target.acceptsSource(net.ParseIP(host)) {
		return nil, fmt.Errorf("unexpected SIP responder address")
	}
	reqID, reqSeq := req.CallID(), req.CSeq()
	resID, resSeq := res.CallID(), res.CSeq()
	if reqID == nil || reqSeq == nil || resID == nil || resSeq == nil {
		return nil, fmt.Errorf("SIP %s transaction missing Call-ID or CSeq", req.Method)
	}
	if *resID != *reqID || *resSeq != *reqSeq || reqSeq.MethodName != req.Method {
		return nil, fmt.Errorf("SIP response did not match Call-ID and CSeq")
	}
	return res, nil
}

func sipDigestChallenge(headers []sip.Header) (*digest.Challenge, error) {
	for _, header := range headers {
		challenge, err := digest.ParseChallenge(header.Value())
		if err == nil && challenge.Nonce != "" && digest.CanDigest(challenge) {
			return challenge, nil
		}
	}
	return nil, fmt.Errorf("no supported Digest challenge")
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
