package editor

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/control"
)

func TestPhysicalPTZRequestBoundary(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = "read-only-ptz-test"
	for _, role := range []string{"viewer", "observer", "integration"} {
		s.accounts = append(s.accounts, monitorAccount{Role: role, Code: role + "-ptz-test"})
	}
	const valid = `{"source":"camera","action":"acquire"}`
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"anonymous", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"read only", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+s.readOnlyCode) }, 403},
		{"viewer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer viewer-ptz-test") }, 403},
		{"observer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer observer-ptz-test") }, 403},
		{"integration", func(r *http.Request) { r.Header.Set("Authorization", "Bearer integration-ptz-test") }, 403},
		{"no origin", func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"cross site", func(r *http.Request) { r.Header.Set("Origin", "https://untrusted.invalid") }, 403},
		{"type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 403},
		{"method", func(r *http.Request) { r.Method = "GET" }, 403},
		{"offline", func(*http.Request) {}, 409},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := localRequest(s, "/api/ptz", []byte(valid))
			test.change(r)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != test.want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), s.code) {
				t.Fatalf("unexpected PTZ response status or headers: %d, want %d", w.Code, test.want)
			}
		})
	}
}

func postPhysicalPTZ(t *testing.T, s *Server, body string, status int) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/ptz", []byte(body)))
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "sensitive-test") {
		t.Fatalf("unexpected PTZ status or sensitive detail in response: %d, want %d", w.Code, status)
	}
	return w.Body.Bytes()
}

func TestPhysicalPTZGatewayAndCamera(t *testing.T) {
	var requests, moves, stops atomic.Int32
	var fault atomic.Bool
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		data := string(body)
		var answer string
		switch {
		case strings.Contains(data, "GetCapabilities"):
			answer = fmt.Sprintf(`<GetCapabilitiesResponse><Capabilities><Media><XAddr>http://%s/media</XAddr></Media><PTZ><XAddr>http://%s/ptz</XAddr></PTZ></Capabilities></GetCapabilitiesResponse>`, r.Host, r.Host)
		case strings.Contains(data, "GetProfiles"):
			answer = `<GetProfilesResponse><Profiles token="test"><PTZConfiguration token="config"><NodeToken>node</NodeToken></PTZConfiguration></Profiles></GetProfilesResponse>`
		case strings.Contains(data, "GetConfigurationOptions"):
			answer = `<GetConfigurationOptionsResponse><PTZConfigurationOptions><Spaces><ContinuousPanTiltVelocitySpace><URI>urn:test:pan-tilt</URI><XRange><Min>-1</Min><Max>1</Max></XRange><YRange><Min>-1</Min><Max>1</Max></YRange></ContinuousPanTiltVelocitySpace></Spaces><PTZTimeout><Min>PT0.1S</Min><Max>PT5S</Max></PTZTimeout></PTZConfigurationOptions></GetConfigurationOptionsResponse>`
		case strings.Contains(data, "GetNode"):
			answer = `<GetNodeResponse><PTZNode token="node"><MaximumNumberOfPresets>0</MaximumNumberOfPresets></PTZNode></GetNodeResponse>`
		case strings.Contains(data, "GetStatus"):
			answer = `<GetStatusResponse><PTZStatus><Position><PanTilt x="0.375" y="-0.25"/></Position></PTZStatus></GetStatusResponse>`
		case strings.Contains(data, "ContinuousMove"):
			moves.Add(1)
			answer = "<ContinuousMoveResponse/>"
			if fault.Load() {
				answer = "<s:Fault><s:Reason><s:Text>sensitive-test</s:Text></s:Reason></s:Fault>"
			}
		case strings.Contains(data, "<tptz:Stop"):
			stops.Add(1)
			answer = "<StopResponse/>"
		default:
			t.Error("unexpected ONVIF action")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body>%s</s:Body></s:Envelope>`, answer)
	}))
	t.Cleanup(camera.Close)
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	const acquire = `{"source":"camera","action":"acquire"}`
	if app.Lite {
		stopHistoryGateway(t, s, historyYAML(t, cfg))
		postPhysicalPTZ(t, s, acquire, http.StatusConflict)
		return
	}
	cfg.Sources[0].ONVIF = config.ONVIFConfig{Endpoint: camera.URL + "/device", Username: "test-camera", Password: "sensitive-test"}
	initial := historyYAML(t, cfg)
	stop := stopHistoryGateway(t, s, initial)
	postPhysicalPTZ(t, s, acquire, http.StatusNotFound)
	cfg.Sources[0].ONVIF.WebControl = true
	enabled := historyYAML(t, cfg)
	if err := s.gateway.Reload(enabled); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, enabled, 0600); err != nil {
		t.Fatal(err)
	}
	var editable document
	if err := json.Unmarshal(api(t, s, "config", nil, http.StatusOK), &editable); err != nil || len(editable.Config.Sources) != 1 ||
		!editable.Config.Sources[0].ONVIF.WebControl || editable.Config.Sources[0].ONVIF.Password != "" || editable.Config.Sources[0].ONVIF.Username != "" {
		t.Fatal("workbench configuration did not read Web PTZ setting with redacted credentials")
	}
	for _, invalid := range []string{
		acquire + "{}", acquire + strings.Repeat(" ", 2048),
		`{"source":"camera","action":"acquire","Action":"move"}`,
		`{"source":"camera","action":"acquire","action":"move"}`,
		`{"source":"camera","action":"acquire","pan":null}`,
		`{"source":"camera","action":"acquire","pan":0}`,
		`{"source":"camera","action":"move","pan":1}`,
		`{"source":"camera","action":"move","lease":"sensitive-test","pan":null}`,
		`{"source":"camera","action":"move","lease":"sensitive-test","pan":"1"}`,
		`{"source":"camera","action":"stop","lease":"sensitive-test","pan":0}`,
		`{"source":"camera","action":"preset"}`,
		`{"source":"camera","action":"presets","lease":"x"}`,
		`{"source":"camera","action":"presets","value":0}`,
		`{"source":"camera","action":"goto_preset","lease":"x"}`,
		`{"source":"camera","action":"goto_preset","lease":"x","preset":""}`,
		`{"source":"camera","action":"goto_preset","lease":"x","preset":"p","value":0}`,
		`{"source":"camera","action":"focus","lease":"x","value":null}`,
		`{"source":"camera","action":"focus","lease":"x","value":1,"value":0}`,
		`{"source":"camera","action":"focus","value":0}`,
		`{"source":"camera","action":"iris","lease":"x"}`,
		`{"source":"camera","action":"iris","lease":"x","value":0,"pan":0}`,
		`{"source":"camera","action":"move","lease":"x","value":0,"pan":1}`,
		`{"source":"camera#virtual","action":"acquire"}`,
	} {
		postPhysicalPTZ(t, s, invalid, http.StatusBadRequest)
	}
	if requests.Load() != 0 {
		t.Fatal("startup, disabled or invalid request contacted the camera")
	}
	capabilities := postPhysicalPTZ(t, s, `{"source":"camera","action":"capabilities"}`, 200)
	var axes control.PTZCapabilities
	if err := json.Unmarshal(capabilities, &axes); err != nil || !axes.PanTilt || axes.Zoom {
		t.Fatal("wrong advertised PTZ movements")
	}
	position := postPhysicalPTZ(t, s, `{"source":"camera","action":"position"}`, 200)
	if strings.TrimSpace(string(position)) != `{"pan":0.375,"tilt":-0.25}` || moves.Load() != 0 || stops.Load() != 0 {
		t.Fatal("wrong position or motion triggered by read-only query")
	}
	postPhysicalPTZ(t, s, `{"source":"camera","action":"position"}`, 429)
	postPhysicalPTZ(t, s, `{"source":"camera","action":"presets"}`, 409)
	getLease := func() string {
		t.Helper()
		var lease control.PTZLease
		if err := json.Unmarshal(postPhysicalPTZ(t, s, acquire, 200), &lease); err != nil || lease.Token == "" || lease.MinIntervalMS != 250 {
			t.Fatal("lease response missing token or interval")
		}
		return lease.Token
	}
	lease := getLease()
	postPhysicalPTZ(t, s, acquire, 409)
	command := func(action, extra string, status int) {
		t.Helper()
		postPhysicalPTZ(t, s, fmt.Sprintf(`{"source":"camera","action":%q,"lease":%q%s}`, action, lease, extra), status)
	}
	command("move", `,"zoom":0.5`, 422)
	command("move", `,"pan":-1.1`, 422)
	command("move", `,"pan":0`, 422)
	command("focus", `,"value":0`, 409)
	command("iris", `,"value":0`, 409)
	command("goto_preset", `,"preset":"unknown"`, 409)
	postPhysicalPTZ(t, s, `{"source":"camera","action":"move","lease":"sensitive-test","pan":0.5}`, 409)
	command("move", `,"pan":0.5`, 200)
	command("move", `,"pan":0.5`, 429)
	command("stop", "", 200)
	command("release", "", 200)
	command("move", `,"pan":0.5`, 409)
	if moves.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("unexpected motion calls: %d moves and %d stops", moves.Load(), stops.Load())
	}
	// Reconfiguring a pure RTSP source must retire its old Web controller,
	// even without a SIP listener or any registered platforms.
	cfg.Sources[0].ONVIF.SpeedScale = .3
	if err := s.gateway.Reload(historyYAML(t, cfg)); err != nil {
		t.Fatal(err)
	}
	lease = getLease()
	command("move", `,"tilt":-0.25`, 200)
	if err := s.gateway.Reload(initial); err != nil {
		t.Fatal(err)
	}
	postPhysicalPTZ(t, s, acquire, 404)
	if moves.Load() != 2 || stops.Load() != 2 {
		t.Fatal("source retirement omitted the final Stop")
	}
	if err := s.gateway.Reload(enabled); err != nil {
		t.Fatal(err)
	}
	lease = getLease()
	fault.Store(true)
	command("move", `,"tilt":-0.25`, 502)
	command("release", "", 409)
	stop()
	if moves.Load() != 3 || stops.Load() != 3 {
		t.Fatal("failed Web move was not compensated by a Stop")
	}
}

func TestPhysicalPTZOpticalGatewayActionsAndPermissions(t *testing.T) {
	s := testEditor(t)
	const source = "camera"
	const acquire = `{"source":"camera","action":"acquire"}`
	if app.Lite {
		postPhysicalPTZ(t, s, `{"source":"camera","action":"presets"}`, 409)
		return
	}
	var moves, ptzStops, focusStops, irisWrites atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("failed to read fake ONVIF request")
			w.WriteHeader(400)
			return
		}
		data := string(body)
		var answer string
		switch {
		case strings.Contains(data, "GetCapabilities"):
			answer = fmt.Sprintf(`<GetCapabilitiesResponse><Capabilities><Media><XAddr>http://%s/media</XAddr></Media><PTZ><XAddr>http://%s/ptz</XAddr></PTZ><Imaging><XAddr>http://%s/imaging</XAddr></Imaging></Capabilities></GetCapabilitiesResponse>`, r.Host, r.Host, r.Host)
		case strings.Contains(data, "GetProfiles"):
			answer = `<GetProfilesResponse><Profiles token="test"><PTZConfiguration token="config"><NodeToken>node</NodeToken></PTZConfiguration><VideoSourceConfiguration token="video"><SourceToken>imager</SourceToken></VideoSourceConfiguration></Profiles></GetProfilesResponse>`
		case strings.Contains(data, "GetConfigurationOptions"):
			answer = `<GetConfigurationOptionsResponse><PTZConfigurationOptions><Spaces/><PTZTimeout><Min>PT1S</Min><Max>PT1S</Max></PTZTimeout></PTZConfigurationOptions></GetConfigurationOptionsResponse>`
		case strings.Contains(data, "GetNode"):
			answer = `<GetNodeResponse><PTZNode token="node"><MaximumNumberOfPresets>2</MaximumNumberOfPresets></PTZNode></GetNodeResponse>`
		case strings.Contains(data, "GetPresets"):
			answer = `<GetPresetsResponse><Preset token="entrance"><Name>入口</Name></Preset></GetPresetsResponse>`
		case strings.Contains(data, "GetImagingSettings"):
			answer = `<GetImagingSettingsResponse><ImagingSettings><Focus><AutoFocusMode>MANUAL</AutoFocusMode></Focus><Exposure><Mode>MANUAL</Mode></Exposure></ImagingSettings></GetImagingSettingsResponse>`
		case strings.Contains(data, "GetMoveOptions"):
			answer = `<GetMoveOptionsResponse><MoveOptions><Absolute><Position><Min>0</Min><Max>1</Max></Position></Absolute></MoveOptions></GetMoveOptionsResponse>`
		case strings.Contains(data, "<timg:GetOptions"):
			answer = `<GetOptionsResponse><ImagingOptions><Exposure><Mode>MANUAL</Mode><Iris><Min>0</Min><Max>2</Max></Iris></Exposure></ImagingOptions></GetOptionsResponse>`
		case strings.Contains(data, "GotoPreset"):
			moves.Add(1)
			answer = "<GotoPresetResponse/>"
		case strings.Contains(data, "<timg:Move>"):
			if !strings.Contains(data, "<tt:Position>0</tt:Position>") {
				t.Error("focus lost explicit zero")
			}
			moves.Add(1)
			answer = "<MoveResponse/>"
		case strings.Contains(data, "<timg:SetImagingSettings>"):
			if !strings.Contains(data, "<tt:Iris>0</tt:Iris>") {
				t.Error("iris lost explicit zero")
			}
			irisWrites.Add(1)
			answer = "<SetImagingSettingsResponse/>"
		case strings.Contains(data, "<tptz:Stop"):
			ptzStops.Add(1)
			answer = "<StopResponse/>"
		case strings.Contains(data, "<timg:Stop>"):
			focusStops.Add(1)
			answer = "<StopResponse/>"
		default:
			t.Error("unexpected simulated ONVIF action")
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body>%s</s:Body></s:Envelope>`, answer)
	}))
	t.Cleanup(camera.Close)
	cfg := historyLocalConfig(t)
	cfg.Sources[0].ONVIF = config.ONVIFConfig{Endpoint: camera.URL + "/device", Username: "test-camera", Password: "sensitive-test", WebControl: true}
	stopHistoryGateway(t, s, historyYAML(t, cfg))
	const list = `{"source":"camera","action":"presets"}`
	s.readOnlyCode = "read-only-optical-test"
	for _, role := range []string{"viewer", "observer", "integration"} {
		s.accounts = append(s.accounts, monitorAccount{Role: role, Code: role + "-ptz-test"})
	}
	for _, bearer := range []string{s.readOnlyCode, "viewer-ptz-test", "observer-ptz-test", "integration-ptz-test"} {
		for _, body := range []string{list,
			`{"source":"camera","action":"goto_preset","lease":"arbitrary","preset":"entrance"}`,
			`{"source":"camera","action":"focus","lease":"arbitrary","value":0}`,
			`{"source":"camera","action":"iris","lease":"arbitrary","value":0}`,
		} {
			r := localRequest(s, "/api/ptz", []byte(body))
			r.Header.Set("Authorization", "Bearer "+bearer)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("restricted account received HTTP %d for an optical action", w.Code)
			}
		}
	}
	var caps control.PTZCapabilities
	if err := json.Unmarshal(postPhysicalPTZ(t, s, `{"source":"camera","action":"capabilities"}`, 200), &caps); err != nil ||
		!caps.Presets || !caps.FocusAbsolute.Contains(0) || !caps.Iris.Contains(2) || caps.PanTilt || caps.Zoom {
		t.Fatalf("optical capability contract %+v: %v", caps, err)
	}
	if raw := postPhysicalPTZ(t, s, list, 200); strings.TrimSpace(string(raw)) != `{"presets":[{"token":"entrance","name":"入口"}]}` {
		t.Fatal("wrong preset result")
	}
	if moves.Load()+ptzStops.Load()+focusStops.Load()+irisWrites.Load() != 0 {
		t.Fatal("read-only query issued a mutation")
	}
	for _, action := range []struct{ action, args string }{
		{"goto_preset", `,"preset":"entrance"`}, {"focus", `,"value":0`}, {"iris", `,"value":0`},
	} {
		var lease control.PTZLease
		if err := json.Unmarshal(postPhysicalPTZ(t, s, acquire, 200), &lease); err != nil || lease.Token == "" {
			t.Fatal("optical-only source could not grant a lease")
		}
		command := fmt.Sprintf(`{"source":%q,"action":%q,"lease":%q%s}`, source, action.action, lease.Token, action.args)
		var renewed control.PTZLease
		if err := json.Unmarshal(postPhysicalPTZ(t, s, command, 200), &renewed); err != nil || renewed.Token != lease.Token || renewed.ExpiresInMS < 1000 {
			t.Fatal("optical action did not return a valid renewed lease")
		}
		postPhysicalPTZ(t, s, acquire, 409)
		postPhysicalPTZ(t, s, fmt.Sprintf(`{"source":%q,"action":"release","lease":%q}`, source, lease.Token), 200)
		postPhysicalPTZ(t, s, command, 409)
		time.Sleep(260 * time.Millisecond)
	}
	if moves.Load() != 2 || ptzStops.Load() != 2 || focusStops.Load() != 2 || irisWrites.Load() != 1 {
		t.Fatalf("unexpected optical action totals: %d moves, %d PTZ stops, %d Imaging stops, %d iris writes", moves.Load(), ptzStops.Load(), focusStops.Load(), irisWrites.Load())
	}
}
