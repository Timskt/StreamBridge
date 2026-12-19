package onvif

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icholy/digest"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

func TestONVIFControllerUsesDigestAndAdvertisedPTZSpaces(t *testing.T) {
	moves := make(chan string, 2)
	stops := make(chan struct{}, 2)
	const realm, nonce = "camera-test", "fixed-nonce"
	var failMove atomic.Bool
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !validDigest(r, realm, nonce, "camera-user", "camera-secret") {
			w.Header().Add("WWW-Authenticate", `Basic realm="camera-test"`)
			w.Header().Add("WWW-Authenticate", `Digest realm="camera-test", nonce="fixed-nonce", qop="auth", algorithm=MD5`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read SOAP request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		soap := string(body)
		switch {
		case strings.Contains(soap, "GetCapabilities"):
			fmt.Fprintf(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><GetCapabilitiesResponse><Capabilities><Media><XAddr>%s/media</XAddr></Media><PTZ><XAddr>%s/ptz</XAddr></PTZ></Capabilities></GetCapabilitiesResponse></s:Body></s:Envelope>`, server.URL, server.URL)
		case strings.Contains(soap, "GetProfiles"):
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><GetProfilesResponse><Profiles token="profile-1"><Name>PTZ</Name><PTZConfiguration token="ptz-config-1"><NodeToken>ptz-node-1</NodeToken></PTZConfiguration></Profiles></GetProfilesResponse></s:Body></s:Envelope>`)
		case strings.Contains(soap, "GetConfigurationOptions"):
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><GetConfigurationOptionsResponse><PTZConfigurationOptions><Spaces><ContinuousPanTiltVelocitySpace><URI>urn:test:pan-tilt</URI><XRange><Min>-1</Min><Max>1</Max></XRange><YRange><Min>-1</Min><Max>1</Max></YRange></ContinuousPanTiltVelocitySpace><ContinuousZoomVelocitySpace><URI>urn:test:zoom</URI><XRange><Min>-1</Min><Max>1</Max></XRange></ContinuousZoomVelocitySpace></Spaces></PTZConfigurationOptions></GetConfigurationOptionsResponse></s:Body></s:Envelope>`)
		case strings.Contains(soap, "ContinuousMove"):
			if failMove.Load() {
				io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><s:Fault><s:Reason><s:Text>private-detail</s:Text></s:Reason></s:Fault></s:Body></s:Envelope>`)
				return
			}
			moves <- soap
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><ContinuousMoveResponse/></s:Body></s:Envelope>`)
		case strings.Contains(soap, "<tptz:Stop"):
			stops <- struct{}{}
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><StopResponse/></s:Body></s:Envelope>`)
		default:
			t.Error("unexpected SOAP action")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	controller, err := New(config.ONVIFConfig{
		Endpoint: server.URL + "/device", Username: "camera-user", Password: "camera-secret",
		RequestTimeoutSecs: 2, WatchdogSecs: 1, SpeedScale: 0.5,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := controller.Execute(ctx, control.PTZMotion{Pan: 1, Tilt: -0.5, Zoom: 0.5}); err != nil {
		t.Fatal(err)
	}
	select {
	case soap := <-moves:
		for _, expected := range []string{`ProfileToken>profile-1`, `x="0.5"`, `y="-0.25"`, `space="urn:test:pan-tilt"`, `x="0.25"`, `space="urn:test:zoom"`} {
			if !strings.Contains(soap, expected) {
				t.Fatalf("ContinuousMove lacks %q", expected)
			}
		}
	case <-ctx.Done():
		t.Fatal("ContinuousMove was not received")
	}
	if err := controller.Execute(ctx, control.PTZMotion{Stop: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stops:
	case <-ctx.Done():
		t.Fatal("Stop was not received")
	}
	if err := controller.Execute(ctx, control.PTZMotion{Pan: -0.25}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-moves:
	case <-ctx.Done():
		t.Fatal("second ContinuousMove was not received")
	}
	select {
	case <-stops:
	case <-ctx.Done():
		t.Fatal("move watchdog did not send a safety Stop")
	}
	failMove.Store(true)
	if err := controller.Execute(ctx, control.PTZMotion{Zoom: -1}); err == nil || !strings.Contains(err.Error(), "SOAP fault") || strings.Contains(err.Error(), "private-detail") {
		t.Fatal("HTTP 200 SOAP fault was not safely reported as a failed move")
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stops:
	case <-ctx.Done():
		t.Fatal("shutdown did not stop an outstanding motion")
	}
}

func TestONVIFTransportRejectsHostPortAndSchemeChanges(t *testing.T) {
	base, err := newDigestTransport("camera", "secret")
	if err != nil {
		t.Fatal(err)
	}
	base.allowedHost = "camera.invalid"
	base.allowedScheme = "https"
	base.allowedPort = "443"
	for _, value := range []string{"http://camera.invalid/onvif", "https://camera.invalid:8443/onvif", "https://other.invalid/onvif"} {
		req, requestErr := http.NewRequest(http.MethodPost, value, http.NoBody)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		if _, roundTripErr := base.RoundTrip(req); roundTripErr == nil {
			t.Fatalf("expected ONVIF endpoint policy to reject %s", value)
		}
	}
	base.CloseIdleConnections()
}

func TestScaledVelocityRejectsNonFiniteRanges(t *testing.T) {
	if _, err := scaledVelocity(1, -1, math.NaN(), 0.5); err == nil {
		t.Fatal("expected NaN velocity range to be rejected")
	}
}

func TestScaledVelocityHonorsAdvertisedDirection(t *testing.T) {
	if _, err := scaledVelocity(1, 0, 0, 0.5); err == nil {
		t.Fatal("expected unsupported positive range")
	}
	if value, err := scaledVelocity(-0.5, -2, 2, 0.5); err != nil || value != -0.5 {
		t.Fatalf("scaled velocity = %v, %v", value, err)
	}
}

func validDigest(r *http.Request, realm, nonce, username, password string) bool {
	header := r.Header.Get("Authorization")
	if !digest.IsDigest(header) {
		return false
	}
	credentials, err := digest.ParseCredentials(header)
	if err != nil || credentials.Username != username {
		return false
	}
	challenge := &digest.Challenge{Realm: realm, Nonce: nonce, QOP: []string{"auth"}, Algorithm: "MD5"}
	expected, err := digest.Digest(challenge, digest.Options{
		Method: r.Method, URI: r.URL.RequestURI(), Username: username, Password: password,
		Count: credentials.Nc, Cnonce: credentials.Cnonce,
	})
	return err == nil && expected.Response == credentials.Response
}
