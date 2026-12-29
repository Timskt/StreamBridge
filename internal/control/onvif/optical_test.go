package onvif

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

const (
	opticalTestUser   = "operator-fixture"
	opticalTestSecret = "soap-fixture"
)

type opticalCameraFixture struct {
	remote      atomic.Bool
	imagingOnly bool
	manual      atomic.Bool
	stopFault   atomic.Bool
	moveFault   atomic.Bool
	moveBlock   atomic.Bool
	duplicate   atomic.Bool
	badRange    atomic.Bool
	stopSeen    atomic.Int32
	moveSeen    atomic.Int32
	writes      chan string
}

func (f *opticalCameraFixture) open(t *testing.T) *Controller {
	t.Helper()
	f.manual.Store(true)
	f.writes = make(chan string, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !validDigest(r, "optics", "fake-nonce", opticalTestUser, opticalTestSecret) {
			w.Header().Set("WWW-Authenticate", `Digest realm="optics", nonce="fake-nonce", qop="auth", algorithm=MD5`)
			w.WriteHeader(401)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		action, err := soapAction(strings.NewReader(string(data)))
		if err != nil {
			t.Error("request lacks a single SOAP action")
			w.WriteHeader(400)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/imaging") {
			var wire struct {
				Token struct {
					Username string `xml:"Username"`
					Password string `xml:"Password"`
					Nonce    string `xml:"Nonce"`
					Created  string `xml:"Created"`
				} `xml:"Header>Security>UsernameToken"`
				Body struct {
					Command struct {
						XMLName xml.Name
						Source  string `xml:"VideoSourceToken"`
					} `xml:",any"`
				} `xml:"Body"`
			}
			if err := xml.Unmarshal(data, &wire); err != nil {
				t.Errorf("decode Imaging SOAP: %v", err)
			}
			nonce, _ := base64.StdEncoding.DecodeString(wire.Token.Nonce)
			digest := sha1.Sum(append(nonce, []byte(wire.Token.Created+opticalTestSecret)...))
			if wire.Token.Username != opticalTestUser || len(nonce) != 16 || wire.Token.Created == "" ||
				wire.Token.Password != base64.StdEncoding.EncodeToString(digest[:]) {
				t.Error("invalid WS-Security UsernameToken digest")
			}
			if wire.Body.Command.XMLName.Space != imagingNamespace || wire.Body.Command.Source != "imager-1" ||
				!strings.Contains(r.Header.Get("Content-Type"), imagingNamespace+"/"+action) {
				t.Error("Imaging action did not use selected video source or SOAP action")
			}
		}
		var contents string
		switch action {
		case "GetCapabilities":
			imaging := "http://" + r.Host + "/imaging"
			if f.remote.Load() {
				imaging = "http://unexpected.invalid/imaging"
			}
			contents = fmt.Sprintf(`<Capabilities><Media><XAddr>http://%s/media</XAddr></Media><PTZ><XAddr>http://%s/ptz</XAddr></PTZ><Imaging><XAddr>%s</XAddr></Imaging></Capabilities>`, r.Host, r.Host, imaging)
		case "GetProfiles":
			contents = `<Profiles token="unused"><VideoSourceConfiguration token="wrong"><SourceToken>other-imager</SourceToken></VideoSourceConfiguration></Profiles><Profiles token="p1"><VideoSourceConfiguration token="video-config"><SourceToken>imager-1</SourceToken></VideoSourceConfiguration>`
			if !f.imagingOnly {
				contents += `<PTZConfiguration token="ptz-config"><NodeToken>node-1</NodeToken></PTZConfiguration>`
			}
			contents += `</Profiles>`
		case "GetConfigurationOptions":
			contents = `<PTZConfigurationOptions><Spaces><ContinuousPanTiltVelocitySpace><URI>urn:ptz-test</URI><XRange><Min>-1</Min><Max>1</Max></XRange><YRange><Min>-1</Min><Max>1</Max></YRange></ContinuousPanTiltVelocitySpace></Spaces><PTZTimeout><Min>PT0.1S</Min><Max>PT3S</Max></PTZTimeout></PTZConfigurationOptions>`
		case "GetNode":
			if !strings.Contains(string(data), ">node-1</") {
				t.Error("requested wrong ONVIF preset node")
			}
			contents = `<PTZNode token="node-1"><MaximumNumberOfPresets>3</MaximumNumberOfPresets></PTZNode>`
		case "GetPresets":
			if !strings.Contains(string(data), ">p1</") {
				t.Error("requested wrong ONVIF preset profile")
			}
			contents = `<Preset token="a&amp;b"><Name>入口</Name></Preset>`
			if f.duplicate.Load() {
				contents += contents
			}
		case "GetImagingSettings":
			mode := "AUTO"
			if f.manual.Load() {
				mode = "MANUAL"
			}
			contents = fmt.Sprintf(`<ImagingSettings><Exposure><Mode>%s</Mode></Exposure><Focus><AutoFocusMode>%s</AutoFocusMode></Focus></ImagingSettings>`, mode, mode)
		case "GetMoveOptions":
			contents = `<MoveOptions><Absolute><Position><Min>0</Min><Max>2</Max></Position></Absolute></MoveOptions>`
			if f.badRange.Load() {
				contents = `<MoveOptions><Absolute><Position><Max>2</Max></Position></Absolute></MoveOptions>`
			}
		case "GetOptions":
			contents = `<ImagingOptions><Exposure><Mode>MANUAL</Mode><Mode>AUTO</Mode><Iris><Min>0</Min><Max>4</Max></Iris></Exposure></ImagingOptions>`
		case "Stop":
			f.stopSeen.Add(1)
			f.writes <- r.URL.Path + ":Stop"
			if f.stopFault.Load() {
				w.WriteHeader(503)
				return
			}
		case "GotoPreset", "Move", "SetImagingSettings":
			f.moveSeen.Add(1)
			f.writes <- string(data)
			if f.moveBlock.Load() {
				<-r.Context().Done()
				return
			}
			if f.moveFault.Load() {
				fmt.Fprint(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><s:Fault><Reason>private fixture detail</Reason></s:Fault></s:Body></s:Envelope>`)
				return
			}
		default:
			t.Errorf("unexpected optics SOAP action: %s", action)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><%sResponse>%s</%sResponse></s:Body></s:Envelope>`, action, contents, action)
	}))
	t.Cleanup(server.Close)
	dev, err := New(config.ONVIFConfig{Endpoint: server.URL + "/device", Username: opticalTestUser, Password: opticalTestSecret,
		WebControl: true, ProfileToken: "p1", RequestTimeoutSecs: 2, WatchdogSecs: 2, SpeedScale: .5})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	return dev
}

func (f *opticalCameraFixture) received(t *testing.T, contains string) string {
	t.Helper()
	select {
	case message := <-f.writes:
		if !strings.Contains(message, contains) {
			t.Fatalf("device request lacked %s", contains)
		}
		return message
	case <-time.After(3 * time.Second):
		t.Fatalf("device did not receive %s", contains)
		return ""
	}
}

func TestONVIFOpticalCommandsUseDeviceRangesAndMatchingStops(t *testing.T) {
	fixture := new(opticalCameraFixture)
	dev := fixture.open(t)
	ctx := t.Context()
	features := dev.OpticalCapabilities(ctx)
	if !features.Presets || !features.FocusAbsolute.Contains(0) || features.FocusAbsolute.Contains(2.001) ||
		!features.Iris.Contains(4) || features.Iris.Contains(-.001) || fixture.moveSeen.Load() != 0 || fixture.stopSeen.Load() != 0 {
		t.Fatalf("unexpected capabilities or camera mutation: %+v", features)
	}
	presets, err := dev.Presets(ctx)
	if err != nil || len(presets) != 1 || presets[0].Name != "入口" || presets[0].Token != "a&b" {
		t.Fatalf("presets: %+v, %v", presets, err)
	}
	if sent, err := dev.Optical(ctx, control.OpticalCommand{Action: "goto_preset", Preset: "unknown"}); sent || !errors.Is(err, control.ErrPTZMotion) {
		t.Fatalf("unreported preset moved camera: %v", err)
	}
	if sent, err := dev.Optical(ctx, control.OpticalCommand{Action: "goto_preset", Preset: presets[0].Token}); !sent || err != nil {
		t.Fatalf("preset command: %v", err)
	}
	fixture.received(t, "/ptz:Stop")
	if command := fixture.received(t, "GotoPreset"); !strings.Contains(command, ">a&amp;b</") || !strings.Contains(command, ">p1</") {
		t.Fatal("preset action did not use escaped preset and queried profile")
	}
	if err := dev.StopOptical(ctx); err != nil {
		t.Fatal(err)
	}
	fixture.received(t, "/ptz:Stop")
	if sent, err := dev.Optical(ctx, control.OpticalCommand{Action: "focus", Value: 0}); !sent || err != nil {
		t.Fatalf("focus zero: %v", err)
	}
	fixture.received(t, "/imaging:Stop")
	fixture.received(t, `<timg:Focus><tt:Absolute><tt:Position>0</tt:Position></tt:Absolute></timg:Focus>`)
	fixture.received(t, "/imaging:Stop") // independent watchdog; no browser or lease calls
	if sent, err := dev.Optical(ctx, control.OpticalCommand{Action: "iris", Value: 0}); sent || err != nil {
		t.Fatalf("iris zero: %v", err)
	}
	written := fixture.received(t, `<tt:Exposure><tt:Mode>MANUAL</tt:Mode><tt:Iris>0</tt:Iris></tt:Exposure>`)
	if !strings.Contains(written, `<timg:ForcePersistence>false</timg:ForcePersistence>`) || strings.Contains(written, "Gain") || strings.Contains(written, "ExposureTime") {
		t.Fatal("iris request wrote other settings or enabled persistence")
	}
	fixture.manual.Store(false)
	for _, action := range []string{"focus", "iris"} {
		if sent, err := dev.Optical(ctx, control.OpticalCommand{Action: action, Value: 1}); sent || !errors.Is(err, control.ErrPTZUnavailable) {
			t.Fatalf("%s bypassed fresh manual-mode guard: %v", action, err)
		}
	}
	if fixture.stopSeen.Load() != 4 || fixture.moveSeen.Load() != 3 {
		t.Fatalf("unexpected optics mutations: %d moves and %d stops", fixture.moveSeen.Load(), fixture.stopSeen.Load())
	}
}

func TestONVIFOpticalRejectsUnsafeDeviceResponses(t *testing.T) {
	for _, test := range []string{"foreign service", "incomplete range", "duplicate preset", "stop fault", "move fault"} {
		t.Run(test, func(t *testing.T) {
			fixture := new(opticalCameraFixture)
			fixture.remote.Store(test == "foreign service")
			fixture.badRange.Store(test == "incomplete range")
			fixture.duplicate.Store(test == "duplicate preset")
			dev := fixture.open(t)
			ctx := t.Context()
			web := control.NewWebPTZ(dev, 2*time.Second)
			t.Cleanup(func() { _ = web.Close() })
			features, err := web.Capabilities(ctx)
			if err != nil || !features.PanTilt || !features.Presets {
				t.Fatalf("base capabilities failed: %+v %v", features, err)
			}
			switch test {
			case "foreign service":
				if features.FocusAbsolute != nil || features.Iris != nil {
					t.Fatal("foreign Imaging origin supplied capabilities")
				}
			case "incomplete range":
				if features.FocusAbsolute != nil || features.Iris == nil {
					t.Fatal("missing range bound supplied focus support")
				}
			case "duplicate preset":
				if presets, err := web.Presets(ctx); err == nil || len(presets) != 0 {
					t.Fatal("accepted ambiguous preset tokens")
				}
			case "stop fault", "move fault":
				fixture.stopFault.Store(test == "stop fault")
				fixture.moveFault.Store(test == "move fault")
				lease, err := web.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, err = web.Optical(ctx, lease.Token, control.OpticalCommand{Action: "focus", Value: 1})
				if err == nil || strings.Contains(err.Error(), "private fixture detail") {
					t.Fatal("optical SOAP fault was hidden or leaked details")
				}
				fixture.received(t, "/imaging:Stop")
				if test == "move fault" {
					fixture.received(t, "<timg:Move>")
					fixture.received(t, "/imaging:Stop")
					return
				}
			}
			if fixture.moveSeen.Load() != 0 {
				t.Fatal("unsafe device response permitted an optical mutation")
			}
		})
	}
}

func TestONVIFOpticalRetirementInterruptsInFlightFocusOnImagingOnlyProfile(t *testing.T) {
	fixture := &opticalCameraFixture{imagingOnly: true}
	dev := fixture.open(t)
	web := control.NewWebPTZ(dev, 2*time.Second)
	ctx := t.Context()
	features, err := web.Capabilities(ctx)
	if err != nil || features.PanTilt || features.Zoom || features.Presets || features.FocusAbsolute == nil || features.Iris == nil {
		t.Fatalf("imaging-only profile capabilities: %+v %v", features, err)
	}
	lease, err := web.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fixture.moveBlock.Store(true)
	finished := make(chan error, 1)
	go func() {
		_, err := web.Optical(context.Background(), lease.Token, control.OpticalCommand{Action: "focus", Value: 1})
		finished <- err
	}()
	fixture.received(t, "/imaging:Stop")
	fixture.received(t, "<timg:Move>")
	if err := web.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.received(t, "/imaging:Stop")
	if err := <-finished; !errors.Is(err, control.ErrPTZLease) {
		t.Fatalf("retired controller acknowledged a move: %v", err)
	}
}
