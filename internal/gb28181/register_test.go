package gb28181

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	"streambridge/internal/config"
)

type testClientTransaction struct {
	sip.ClientTransaction
	done      <-chan struct{}
	responses <-chan *sip.Response
}

func (tx testClientTransaction) Done() <-chan struct{}           { return tx.done }
func (testClientTransaction) Err() error                         { return nil }
func (tx testClientTransaction) Responses() <-chan *sip.Response { return tx.responses }
func (testClientTransaction) Terminate()                         {}

type testSIPRequester struct{ sip.ClientTransaction }

func (r testSIPRequester) Request(context.Context, *sip.Request) (sip.ClientTransaction, error) {
	return r.ClientTransaction, nil
}

func newTestSIPClient(t *testing.T) *sipgo.Client {
	t.Helper()
	ua, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ua.Close() })
	client, err := sipgo.NewClient(ua)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestKeepaliveTransactionEndsWithoutResponse(t *testing.T) {
	client := newTestSIPClient(t)
	done := make(chan struct{})
	close(done)
	client.TxRequester = testSIPRequester{testClientTransaction{done: done}}
	manager := &Manager{client: client}
	target := &targetState{cfg: config.Platform{
		Server: "127.0.0.1:5060", ServerID: "registrar", Domain: "example.test", DeviceID: "camera",
	}}
	response, err := manager.exchangeMessage(t.Context(), target, keepaliveXML(target.cfg))
	if err == nil || response != nil {
		t.Fatalf("keepalive returned response %v, error %v", response, err)
	}
}

func TestExchangeValidatesFinalResponse(t *testing.T) {
	client := newTestSIPClient(t)
	manager := &Manager{client: client}
	target := &targetState{serverIPs: []net.IP{net.IPv4(127, 0, 0, 1)}}
	for _, tc := range []struct {
		name      string
		change    func(*sip.Response)
		wantError string
	}{
		{"changed port", nil, ""},
		{"unexpected host", func(r *sip.Response) { r.SetSource("192.0.2.1:5060") }, "address"},
		{"missing call ID", func(r *sip.Response) { r.RemoveHeader("Call-ID") }, "missing"},
		{"missing sequence", func(r *sip.Response) { r.RemoveHeader("CSeq") }, "missing"},
		{"wrong call ID", func(r *sip.Response) { *r.CallID() = "unrelated" }, "did not match"},
		{"wrong sequence", func(r *sip.Response) { r.CSeq().SeqNo++ }, "did not match"},
		{"wrong method", func(r *sip.Response) { r.CSeq().MethodName = sip.MESSAGE }, "did not match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := sip.NewRequest(sip.REGISTER, sip.Uri{Scheme: "sip", Host: "127.0.0.1", Port: 5060})
			id := sip.CallIDHeader("registration")
			req.AppendHeader(&id)
			req.AppendHeader(&sip.CSeqHeader{SeqNo: 42, MethodName: sip.REGISTER})
			res := sip.NewResponse(200, "OK")
			resID := id
			res.AppendHeader(&resID)
			res.AppendHeader(&sip.CSeqHeader{SeqNo: 42, MethodName: sip.REGISTER})
			res.SetSource("127.0.0.1:5080")
			if tc.change != nil {
				tc.change(res)
			}
			responses := make(chan *sip.Response, 1)
			responses <- res
			client.TxRequester = testSIPRequester{testClientTransaction{responses: responses}}
			got, err := manager.exchange(t.Context(), req, target)
			if tc.wantError == "" {
				if err != nil || got != res {
					t.Fatalf("valid response rejected: %v", err)
				}
			} else if got != nil || err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("expected %q error with no response, got %v", tc.wantError, err)
			}
		})
	}
}

func TestDialogContactUsesObservedDefaultPort(t *testing.T) {
	via := &sip.ViaHeader{Params: sip.NewParams()}
	via.Params.Add("Received", "192.0.2.30")
	via.Params.Add("RPort", "5060")
	target := &targetState{
		manager: &Manager{cfg: config.SIPConfig{ListenAddress: "192.0.2.10:15060"}},
		cfg:     config.Platform{DeviceID: "aor"}, observedAddress: observedSIPAddress(via),
	}
	recipient := sip.Uri{Scheme: "sip", Host: "192.0.2.30"}
	if got, mode := target.dialogContact(recipient); got != "sip:aor@192.0.2.30:5060" || mode != "register" {
		t.Fatalf("wrong Contact for implicit SIP port: %s", got)
	}
	recipient.Port = 15061
	if got, mode := target.dialogContact(recipient); got != "sip:aor@192.0.2.10:15060" || mode != "configured" {
		t.Fatalf("used mapped port for unrelated binding: %s", got)
	}
}

func TestGrantedExpiresUsesMatchingContact(t *testing.T) {
	response := &sip.Response{}
	response.AppendHeader(sip.NewHeader("Expires", "1800"))
	contact := &sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: "device", Host: "192.0.2.10", Port: 5060}, Params: sip.NewParams()}
	contact.Params.Add("expires", "900")
	response.AppendHeader(contact)
	if got := grantedExpires(response, 3600, contact); got != 900 {
		t.Fatalf("granted expiry = %d, want 900", got)
	}
	contact.Params.Add("expires", "2400")
	if got := grantedExpires(response, 3600, contact); got != 2400 {
		t.Fatalf("Contact must override Expires, got %d", got)
	}
	other := contact.Clone()
	other.Address.User = "other"
	if got := grantedExpires(response, 3600, other); got != 1800 {
		t.Fatalf("wrong Expires fallback for another contact: %d", got)
	}
	contact.Params.Add("expires", "0")
	if got := grantedExpires(response, 3600, contact); got != 0 {
		t.Fatalf("removed binding treated as granted for %d seconds", got)
	}
}

func TestGrantedExpiresHandlesRewrittenAndAmbiguousBindings(t *testing.T) {
	own := &sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: "device", Host: "192.0.2.10", Port: 5060}}
	response := &sip.Response{}
	response.AppendHeader(sip.NewHeader("Expires", "172800"))
	for _, binding := range []struct {
		contact string
		want    int
	}{
		{"<sip:device@192.0.2.12:5070>;expires=300", 300},
		{"<sip:device@192.0.2.12:5071>;expires=10", 172800},
		{"<sip:device@192.0.2.10:5060>;expires=90", 90},
	} {
		response.AppendHeader(sip.NewHeader("Contact", binding.contact))
		if got := grantedExpires(response, 60, own); got != binding.want {
			t.Fatalf("granted expiry = %d, want %d", got, binding.want)
		}
	}
}

func TestSipDigestChallengeSelectsDigestFromMultipleHeaders(t *testing.T) {
	headers := []sip.Header{
		sip.NewHeader("WWW-Authenticate", `Basic realm="example"`),
		sip.NewHeader("WWW-Authenticate", `Digest realm="example", nonce="nonce", qop="auth", algorithm=MD5`),
	}
	challenge, err := sipDigestChallenge(headers)
	if err != nil {
		t.Fatal(err)
	}
	if challenge.Realm != "example" || !digest.CanDigest(challenge) {
		t.Fatalf("unexpected challenge: %+v", challenge)
	}
}

func TestRegistrationIdentityDefaultsToDeviceID(t *testing.T) {
	target := &targetState{cfg: config.Platform{DeviceID: "device-id", Username: "auth-user"}}
	if got := target.registrationID(); got != "device-id" {
		t.Fatalf("registration identity = %q, want device-id", got)
	}
	target.cfg.RegistrationID = "registration-id"
	if got := target.registrationID(); got != "registration-id" {
		t.Fatalf("registration identity = %q, want explicit ID", got)
	}
}
