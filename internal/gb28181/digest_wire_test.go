package gb28181

import (
	"testing"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
)

func sendRegistrationChallenge(t *testing.T, p *testPlatform, req *sip.Request, proxy bool, challenge digest.Challenge) {
	t.Helper()
	code, header := 401, "WWW-Authenticate"
	if proxy {
		code, header = 407, "Proxy-Authenticate"
	}
	res := sip.NewResponseFromRequest(req, code, "Digest required", nil)
	res.AppendHeader(sip.NewHeader(header, challenge.String()))
	p.send(t, res)
}

func TestRegisterProxyAndRegistrarDigestOnWire(t *testing.T) {
	p := startPlatform(t, 60)
	first := p.read(t).(*sip.Request)
	identity := p.manager.targets[0].cfg
	proxy := digest.Challenge{Realm: "proxy", Nonce: "proxy-1", QOP: []string{"auth"}}
	origin := digest.Challenge{Realm: "domain", Nonce: "registrar-1", QOP: []string{"auth"}}
	check := func(req *sip.Request, header string, ch digest.Challenge, nc int) string {
		t.Helper()
		cred, err := digest.ParseCredentials(headerValue(req, header))
		if err != nil || len(req.GetHeaders(header)) != 1 || cred.Nonce != ch.Nonce || cred.Nc != nc || cred.Username != identity.Username || cred.URI != req.Recipient.String() {
			t.Fatalf("invalid %s identity or nonce count at CSeq %d", header, req.CSeq().SeqNo)
		}
		expected, err := digest.Digest(&ch, digest.Options{Method: "REGISTER", URI: cred.URI, Username: identity.Username, Password: identity.Password, Cnonce: cred.Cnonce, Count: nc})
		if err != nil || cred.Response != expected.Response {
			t.Fatalf("invalid %s response at CSeq %d", header, req.CSeq().SeqNo)
		}
		return cred.Cnonce
	}
	branches := make(map[string]bool)
	read := func(seq uint32) *sip.Request {
		t.Helper()
		req := p.read(t).(*sip.Request)
		if req.Method != sip.REGISTER || *req.CallID() != *first.CallID() || req.CSeq().SeqNo != seq || req.Contact().Address.User != identity.RegistrationUser() {
			t.Fatalf("registration sequence or identity changed at CSeq %d", seq)
		}
		branch, _ := req.Via().Params.Get("branch")
		if branch == "" || branches[branch] || len(req.GetHeaders("Via")) != 1 {
			t.Fatal("expected a fresh Via for every transaction")
		}
		branches[branch] = true
		return req
	}
	sendRegistrationChallenge(t, p, first, true, proxy)
	second := read(2)
	cnonce := check(second, "Proxy-Authorization", proxy, 1)
	sendRegistrationChallenge(t, p, second, false, origin)
	third := read(3)
	if check(third, "Proxy-Authorization", proxy, 2) != cnonce {
		t.Fatal("proxy cnonce changed when adding registrar credentials")
	}
	check(third, "Authorization", origin, 1)
	origin.Stale, origin.Nonce = true, "registrar-2"
	sendRegistrationChallenge(t, p, third, false, origin)
	fourth := read(4)
	check(fourth, "Authorization", origin, 1)
	if check(fourth, "Proxy-Authorization", proxy, 3) != cnonce {
		t.Fatal("new registrar nonce reset the independent proxy credentials")
	}
	p.send(t, sip.NewResponseFromRequest(fourth, 200, "OK", nil))
	waitScheduledTargetState(t, p.manager, "registered")
	p.cancel()
	cleanup := read(5)
	if headerValue(cleanup, "Expires") != "0" || cleanup.GetHeader("Authorization") != nil || cleanup.GetHeader("Proxy-Authorization") != nil {
		t.Fatal("unregister inherited credentials from an earlier transaction chain")
	}
	p.send(t, sip.NewResponseFromRequest(cleanup, 200, "OK", nil))
}

func TestRegisterDigestLimitsStaleRetriesOnWire(t *testing.T) {
	for _, tc := range []struct {
		name    string
		second  digest.Challenge
		refresh bool
	}{
		{"rejected", digest.Challenge{Realm: "domain", Nonce: "new"}, false},
		{"same nonce", digest.Challenge{Realm: "domain", Nonce: "initial", Stale: true}, false},
		{"realm changed", digest.Challenge{Realm: "other", Nonce: "new", Stale: true}, false},
		{"refresh once", digest.Challenge{Realm: "domain", Nonce: "new", Stale: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := startPlatform(t, 60)
			first := p.read(t).(*sip.Request)
			sendRegistrationChallenge(t, p, first, false, digest.Challenge{Realm: "domain", Nonce: "initial"})
			second := p.read(t).(*sip.Request)
			sendRegistrationChallenge(t, p, second, false, tc.second)
			last := second
			if tc.refresh {
				last = p.read(t).(*sip.Request)
				cred, err := digest.ParseCredentials(headerValue(last, "Authorization"))
				if err != nil || cred.Nonce != tc.second.Nonce || last.CSeq().SeqNo != 3 || *last.CallID() != *first.CallID() {
					t.Fatal("stale nonce did not trigger an authenticated retry")
				}
				sendRegistrationChallenge(t, p, last, false, digest.Challenge{Realm: "domain", Nonce: "new-again", Stale: true})
			}
			waitScheduledTargetState(t, p.manager, "retrying")
			p.cancel()
			cleanup := p.read(t).(*sip.Request)
			if headerValue(cleanup, "Expires") != "0" || cleanup.CSeq().SeqNo != last.CSeq().SeqNo+1 {
				t.Fatal("Digest challenge exceeded its retry limit")
			}
			p.send(t, sip.NewResponseFromRequest(cleanup, 200, "OK", nil))
		})
	}
}
