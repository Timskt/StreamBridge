package editor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestLiveConsoleBrowserAgainstGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_LIVE_CONSOLE_BROWSER") != "1" || app.Lite {
		t.Skip("set STREAMBRIDGE_LIVE_CONSOLE_BROWSER=1 for the Standard live console integration")
	}
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	frames, format := directorH264Fixture(t)
	cameraURL, camera := startDirectorCamera(t, format, frames)
	var ptz consoleCamera
	soap := httptest.NewServer(&ptz)
	t.Cleanup(soap.Close)

	code, viewer, secondViewer := "sbw-"+randomLocalID(t), "sbw-"+randomLocalID(t), "sbw-"+randomLocalID(t)
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	lan, err := ListenWithCodeAt(path, "0.0.0.0:0", code)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lan.Close() })
	tlsEditor, err := ListenWithCodeAt(path, "127.0.0.1:0", code)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tlsEditor.Close() })
	tlsEditor.SetSecureScheme(true)
	cert, key, _ := writeLoopbackCertificate(t)
	account := fmt.Sprintf(`[{"id":"guest","role":"viewer","code":%q,"streams":["cam/mask"]},{"id":"second","role":"viewer","code":%q,"streams":["cam/mask","test"]}]`, viewer, secondViewer)
	for _, server := range []*Server{lan, tlsEditor} {
		if err := server.ConfigureAccounts(account); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Config{
		RTSPListen: fmt.Sprintf("127.0.0.1:%d", loopbackPort(t)), LogLevel: "error",
		Filters: []config.Filter{{ID: "mask", Width: 320, Height: 180, FPS: 10, BitrateKbps: 500, GOP: 10,
			Layers: []config.FilterLayer{{Type: "mask", X: 0, Y: 0, Width: 80, Height: 80}}}},
		Sources: []config.Source{{
			ID: "cam", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			ONVIF:       config.ONVIFConfig{Endpoint: soap.URL + "/device", WebControl: true, Username: "fake-onvif", Password: randomLocalID(t)},
			RTSPOutputs: []config.RTSPOutput{{Path: "masked", Filter: "mask", Username: "test-reader", Password: randomLocalID(t)}},
		}, {
			ID: "test", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "signal", Username: "test-reader", Password: randomLocalID(t)}},
		}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatal(err)
	}
	var readers consolePreviewReaders
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		done <- app.RunWithOptions(ctx, parsed, "live-console-browser", app.Options{Serve: func(ctx context.Context, g *app.Gateway) error {
			for _, server := range []*Server{lan, tlsEditor} {
				server.gateway, server.snapshot = g, g.Monitor.Current
			}
			listen := func(s *Server) *http.Server {
				return &http.Server{BaseContext: func(net.Listener) context.Context { return ctx },
					Handler: readers.wrap(s, &ptz), ReadHeaderTimeout: 3 * time.Second, MaxHeaderBytes: 8192}
			}
			httpServer, httpsServer := listen(lan), listen(tlsEditor)
			failed := make(chan error, 2)
			go func() { failed <- httpServer.Serve(lan.listener) }()
			go func() { failed <- httpsServer.ServeTLS(tlsEditor.listener, cert, key) }()
			close(ready)
			defer httpServer.Close()
			defer httpsServer.Close()
			select {
			case err := <-failed:
				return err
			case <-ctx.Done():
				shutdown, stop := context.WithTimeout(context.Background(), 2*time.Second)
				defer stop()
				return errors.Join(httpServer.Shutdown(shutdown), httpsServer.Shutdown(shutdown))
			}
		}})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("test gateway shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("test gateway did not shut down")
		}
	})
	select {
	case <-ready:
	case <-time.After(7 * time.Second):
		t.Fatal("test gateway did not start")
	}
	processCtx, processCancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer processCancel()
	command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "live-console-smoke.cjs"))
	command.Env = append(os.Environ(),
		"STREAMBRIDGE_LIVE_URL="+lan.Address(), "STREAMBRIDGE_LIVE_TLS_URL="+tlsEditor.Address(),
		"STREAMBRIDGE_LIVE_CODE="+code, "STREAMBRIDGE_VIEWER_CODE="+viewer,
		"STREAMBRIDGE_SECOND_VIEWER_CODE="+secondViewer,
		"STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")),
	)
	output, err := command.CombinedOutput()
	message := strings.NewReplacer(code, "[redacted]", viewer, "[redacted]", secondViewer, "[redacted]").Replace(string(output))
	if err != nil {
		t.Fatalf("live console Chrome check: %v\n%s", err, message)
	}
	t.Log(strings.TrimSpace(message))
	if readers.active.Load() != 0 || readers.opened.Load() != readers.closed.Load() {
		t.Fatalf("preview connection leak: %d active, %d opened, %d closed", readers.active.Load(), readers.opened.Load(), readers.closed.Load())
	}
	if err := camera.waitForNoSessions(4 * time.Second); err != nil {
		t.Fatal("the last browser did not release the shared RTSP input")
	}
}

type consolePreviewReaders struct {
	active, opened, closed atomic.Int32
	interrupt              atomic.Pointer[context.CancelFunc]
}

func (c *consolePreviewReaders) wrap(editor *Server, camera *consoleCamera) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/preview":
			ctx, stop := context.WithCancel(r.Context())
			defer stop()
			c.active.Add(1)
			c.opened.Add(1)
			defer c.active.Add(-1)
			defer c.closed.Add(1)
			c.interrupt.Store(&stop)
			defer c.interrupt.CompareAndSwap(&stop, nil)
			editor.ServeHTTP(w, r.WithContext(ctx))
		case "/__console_test/state":
			if r.Header.Get("Authorization") != "Bearer "+editor.code {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodPost {
				switch r.URL.Query().Get("action") {
				case "interrupt":
					if stop := c.interrupt.Load(); stop != nil {
						(*stop)()
					}
				case "hold_move":
					camera.holdMove.Store(true)
				case "allow_move":
					camera.holdMove.Store(false)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]int32{"active": c.active.Load(), "opened": c.opened.Load(),
				"closed": c.closed.Load(), "moves": camera.moves.Load(), "stops": camera.stops.Load(), "canceled_moves": camera.canceledMoves.Load(),
				"gotopreset": camera.gotoPreset.Load(), "focus": camera.focus.Load(), "iris": camera.iris.Load(), "focus_stops": camera.focusStops.Load()})
		default:
			editor.ServeHTTP(w, r)
		}
	})
}

type consoleCamera struct {
	moves, stops, canceledMoves atomic.Int32
	gotoPreset, focus, iris     atomic.Int32
	focusStops                  atomic.Int32
	holdMove                    atomic.Bool
}

func (c *consoleCamera) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	body := string(data)
	var response string
	switch {
	case strings.Contains(body, "GetCapabilities"):
		response = fmt.Sprintf(`<GetCapabilitiesResponse><Capabilities><Media><XAddr>http://%s/media</XAddr></Media><PTZ><XAddr>http://%s/ptz</XAddr></PTZ><Imaging><XAddr>http://%s/imaging</XAddr></Imaging></Capabilities></GetCapabilitiesResponse>`, r.Host, r.Host, r.Host)
	case strings.Contains(body, "GetProfiles"):
		response = `<GetProfilesResponse><Profiles token="profile"><VideoSourceConfiguration token="video"><SourceToken>imager</SourceToken></VideoSourceConfiguration><PTZConfiguration token="config"><NodeToken>node</NodeToken></PTZConfiguration></Profiles></GetProfilesResponse>`
	case strings.Contains(body, "GetConfigurationOptions"):
		response = `<GetConfigurationOptionsResponse><PTZConfigurationOptions><Spaces><ContinuousPanTiltVelocitySpace><URI>urn:test:pan-tilt</URI><XRange><Min>-1</Min><Max>1</Max></XRange><YRange><Min>-1</Min><Max>1</Max></YRange></ContinuousPanTiltVelocitySpace><ContinuousZoomVelocitySpace><URI>urn:test:zoom</URI><XRange><Min>-1</Min><Max>1</Max></XRange></ContinuousZoomVelocitySpace></Spaces><PTZTimeout><Min>PT0.1S</Min><Max>PT5S</Max></PTZTimeout></PTZConfigurationOptions></GetConfigurationOptionsResponse>`
	case strings.Contains(body, "GetNode"):
		response = `<GetNodeResponse><PTZNode token="node"><MaximumNumberOfPresets>3</MaximumNumberOfPresets></PTZNode></GetNodeResponse>`
	case strings.Contains(body, "GetPresets"):
		response = `<GetPresetsResponse><Preset token="entrance"><Name>门口</Name></Preset></GetPresetsResponse>`
	case strings.Contains(body, "GetMoveOptions"):
		response = `<GetMoveOptionsResponse><MoveOptions><Absolute><Position><Min>0</Min><Max>2</Max></Position></Absolute></MoveOptions></GetMoveOptionsResponse>`
	case strings.Contains(body, "GetOptions"):
		response = `<GetOptionsResponse><ImagingOptions><Exposure><Mode>MANUAL</Mode><Iris><Min>0</Min><Max>4</Max></Iris></Exposure></ImagingOptions></GetOptionsResponse>`
	case strings.Contains(body, "GetImagingSettings"):
		response = `<GetImagingSettingsResponse><ImagingSettings><Exposure><Mode>MANUAL</Mode></Exposure><Focus><AutoFocusMode>MANUAL</AutoFocusMode></Focus></ImagingSettings></GetImagingSettingsResponse>`
	case strings.Contains(body, "GetStatus"):
		response = `<GetStatusResponse><PTZStatus><Position><PanTilt x="0.375" y="-0.25"/><Zoom x="0.2"/></Position></PTZStatus></GetStatusResponse>`
	case strings.Contains(body, "ContinuousMove"):
		c.moves.Add(1)
		if c.holdMove.Load() {
			select {
			case <-r.Context().Done():
				c.canceledMoves.Add(1)
			case <-time.After(time.Second):
			}
			return
		}
		response = "<ContinuousMoveResponse/>"
	case strings.Contains(body, "<tptz:Stop"):
		c.stops.Add(1)
		response = "<StopResponse/>"
	case strings.Contains(body, "<timg:Stop"):
		c.focusStops.Add(1)
		response = "<StopResponse/>"
	case strings.Contains(body, "GotoPreset") && strings.Contains(body, ">entrance<"):
		c.gotoPreset.Add(1)
		response = "<GotoPresetResponse/>"
	case strings.Contains(body, "<timg:Move") && strings.Contains(body, "<tt:Position>0</tt:Position>"):
		c.focus.Add(1)
		response = "<MoveResponse/>"
	case strings.Contains(body, "<timg:SetImagingSettings") && strings.Contains(body, "<tt:Iris>0</tt:Iris>"):
		c.iris.Add(1)
		response = "<SetImagingSettingsResponse/>"
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	fmt.Fprintf(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body>%s</s:Body></s:Envelope>`, response)
}
