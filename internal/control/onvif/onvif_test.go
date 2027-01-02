package onvif

import (
	"context"
	"errors"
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
	var stopFailures atomic.Int32
	var timeoutRange atomic.Value
	timeoutRange.Store("<PTZTimeout><Min>PT0.1S</Min><Max>PT5S</Max></PTZTimeout>")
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
			fmt.Fprintf(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><GetConfigurationOptionsResponse><PTZConfigurationOptions><Spaces><ContinuousPanTiltVelocitySpace><URI>urn:test:pan-tilt</URI><XRange><Min>-1</Min><Max>1</Max></XRange><YRange><Min>-1</Min><Max>1</Max></YRange></ContinuousPanTiltVelocitySpace><ContinuousZoomVelocitySpace><URI>urn:test:zoom</URI><XRange><Min>-1</Min><Max>1</Max></XRange></ContinuousZoomVelocitySpace></Spaces>%s</PTZConfigurationOptions></GetConfigurationOptionsResponse></s:Body></s:Envelope>`, timeoutRange.Load())
		case strings.Contains(soap, "<tptz:GetStatus"):
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><GetStatusResponse><PTZStatus><Position><PanTilt x="0.25" y="-0.5" space="urn:test:position"/></Position></PTZStatus></GetStatusResponse></s:Body></s:Envelope>`)
		case strings.Contains(soap, "ContinuousMove"):
			moves <- soap
			if failMove.Load() {
				io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><s:Fault><s:Reason><s:Text>private-detail</s:Text></s:Reason></s:Fault></s:Body></s:Envelope>`)
				return
			}
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><ContinuousMoveResponse/></s:Body></s:Envelope>`)
		case strings.Contains(soap, "<tptz:Stop"):
			if stopFailures.Load() > 0 {
				stopFailures.Add(-1)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			stops <- struct{}{}
			io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><StopResponse/></s:Body></s:Envelope>`)
		default:
			t.Error("unexpected SOAP action")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := config.ONVIFConfig{
		Endpoint: server.URL + "/device", Username: "camera-user", Password: "camera-secret",
		RequestTimeoutSecs: 2, WatchdogSecs: 1, SpeedScale: 0.5,
	}
	controller, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nextMove := func() string {
		t.Helper()
		select {
		case soap := <-moves:
			return soap
		case <-ctx.Done():
			t.Fatal("ContinuousMove was not received")
			return ""
		}
	}
	capabilities, err := controller.Capabilities(ctx)
	if err != nil || !capabilities.PanTilt || !capabilities.Zoom {
		t.Fatalf("PTZ capabilities were not discovered: %+v, %v", capabilities, err)
	}
	position, err := controller.Position(ctx)
	if err != nil || position.Pan == nil || *position.Pan != .25 || position.Tilt == nil || *position.Tilt != -.5 || position.Zoom != nil {
		t.Fatalf("PTZ raw/absent axes were not preserved: %+v, %v", position, err)
	}
	if len(moves) != 0 || len(stops) != 0 {
		t.Fatal("capability/position queries sent a motion command")
	}
	if err := controller.Execute(ctx, control.PTZMotion{Pan: 1, Tilt: -0.5, Zoom: 0.5}); err != nil {
		t.Fatal(err)
	}
	soap := nextMove()
	for _, expected := range []string{`ProfileToken>profile-1`, `x="0.5"`, `y="-0.25"`, `space="urn:test:pan-tilt"`, `x="0.25"`, `space="urn:test:zoom"`} {
		if !strings.Contains(soap, expected) {
			t.Fatalf("ContinuousMove lacks %q", expected)
		}
	}
	for _, step := range []struct {
		motion control.PTZMotion
		zero   string
	}{
		{control.PTZMotion{Tilt: 1}, `x="0" space="urn:test:zoom"`},
		{control.PTZMotion{Zoom: -1}, `x="0" y="0" space="urn:test:pan-tilt"`},
	} {
		if err := controller.Execute(ctx, step.motion); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(nextMove(), step.zero) {
			t.Fatalf("GB PTZ change of axis did not reset %q", step.zero)
		}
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
	nextMove()
	select {
	case <-stops:
	case <-ctx.Done():
		t.Fatal("move watchdog did not send a safety Stop")
	}
	failAxisSwitchAndStop := func() {
		t.Helper()
		failMove.Store(false)
		if err := controller.Execute(ctx, control.PTZMotion{Zoom: 0.5}); err != nil {
			t.Fatal(err)
		}
		nextMove()
		failMove.Store(true)
		if err := controller.Execute(ctx, control.PTZMotion{Pan: -0.5}); err == nil || !strings.Contains(err.Error(), "SOAP fault") || strings.Contains(err.Error(), "private-detail") {
			t.Fatal("HTTP 200 SOAP fault was not safely reported as a failed move")
		}
		if !strings.Contains(nextMove(), `x="0" space="urn:test:zoom"`) {
			t.Fatal("failed axis switch did not attempt to reset zoom")
		}
		stopFailures.Store(1)
		if err := controller.Execute(ctx, control.PTZMotion{Stop: true}); err == nil {
			t.Fatal("camera rejected Stop but the controller reported success")
		}
	}
	failAxisSwitchAndStop()
	select {
	case <-stops:
	case <-ctx.Done():
		t.Fatal("watchdog did not stop the outstanding motion after failed axis switch and Stop")
	}
	failAxisSwitchAndStop()
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stops:
	case <-ctx.Done():
		t.Fatal("shutdown did not stop an outstanding motion")
	}

	failMove.Store(false)
	for _, tc := range []struct {
		name, limits, timeout string
	}{
		{"one second cap", "<PTZTimeout><Min>PT0.1S</Min><Max>PT8S</Max></PTZTimeout>", "PT1S"},
		{"fractional maximum", "<PTZTimeout><Min>PT0.1S</Min><Max>PT0.75S</Max></PTZTimeout>", "PT0.75S"},
		{"minimum exceeds safe cap", "<PTZTimeout><Min>PT2S</Min><Max>PT8S</Max></PTZTimeout>", ""},
		{"invalid range", "<PTZTimeout><Min>PT2S</Min><Max>invalid</Max></PTZTimeout>", ""},
		{"missing range", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeoutRange.Store(tc.limits)
			cfg := cfg
			cfg.WatchdogSecs = 8
			camera, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			web := control.NewWebPTZ(camera, 8*time.Second)
			t.Cleanup(func() { _ = web.Close() })
			capabilities, err := web.Capabilities(t.Context())
			if err != nil || capabilities.PanTilt != (tc.timeout != "") || capabilities.Zoom != (tc.timeout != "") {
				t.Fatalf("mismatched safe capabilities: %+v, %v", capabilities, err)
			}
			lease, err := web.Acquire(t.Context())
			if tc.timeout == "" {
				if !errors.Is(err, control.ErrPTZUnavailable) || len(moves) != 0 || len(stops) != 0 {
					t.Fatalf("unsafe camera received control: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := web.Move(t.Context(), lease.Token, control.PTZMotion{Tilt: 1}); err != nil {
				t.Fatal(err)
			}
			select {
			case soap := <-moves:
				for _, expected := range []string{"Timeout>" + tc.timeout, `y="0.5"`, `x="0" space="urn:test:zoom"`} {
					if !strings.Contains(soap, expected) {
						t.Fatalf("motion did not send %q", expected)
					}
				}
			case <-time.After(time.Second):
				t.Fatal("Web move not observed")
			}
			if err := web.Stop(lease.Token, true); err != nil {
				t.Fatal(err)
			}
			select {
			case <-stops:
			case <-time.After(time.Second):
				t.Fatal("release did not send Stop")
			}
		})
	}

	timeoutRange.Store("<PTZTimeout><Min>PT0S</Min><Max>PT0.1S</Max></PTZTimeout>")
	camera, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = camera.Close() })
	stopFailures.Store(2)
	if err := camera.Execute(t.Context(), control.PTZMotion{Pan: .1, MaxDuration: control.WebPTZMoveTimeout}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-moves:
	case <-time.After(time.Second):
		t.Fatal("short move was not observed")
	}
	select {
	case <-stops:
		if stopFailures.Load() != 0 {
			t.Fatal("did not retry both failed Stops")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog failed to retry Stop")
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
