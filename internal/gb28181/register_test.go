package gb28181

import (
	"testing"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	"streambridge/internal/config"
)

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
