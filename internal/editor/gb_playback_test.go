package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

const gbPlaybackAPI = "/api/gb/playback"
const gbPlaybackReader = "test-reader-code"

func TestGBPlaybackTCPAccess(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	const query = "playback_id=42&started_unix_ms=1234"
	get := func(code, query string, post, crossOrigin bool, want int) []byte {
		t.Helper()
		req := localRequest(s, "/api/gb/tcp?"+query, nil)
		req.Header.Set("Authorization", "Bearer "+code)
		if post {
			req.Method = http.MethodPost
		}
		if crossOrigin {
			req.Header.Set("Origin", "https://other.invalid")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != want || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected TCP observation response %d, want %d without caching", rec.Code, want)
		}
		return rec.Body.Bytes()
	}
	get("", query, false, false, 401)
	get(s.code, query, true, false, 405)
	get(s.code, query, false, true, 403)
	get(s.code, query, false, false, 409)
	get(s.readOnlyCode, query, true, false, 403)
	for _, role := range []string{"viewer", "observer", "integration"} {
		account := monitorAccount{ID: role, Code: rand.Text(), Role: role, Streams: []string{"cam"}}
		s.accounts = []monitorAccount{account}
		get(account.Code, query, false, false, 403)
	}
	s.gateway = &app.Gateway{}
	reads := 0
	s.snapshot = func() status.Snapshot {
		reads++
		return status.Snapshot{Playbacks: []status.Playback{{ID: 42, StartedUnixMS: 1234, Source: "cam", Target: "local-only", Transport: "udp"}}}
	}
	for _, invalid := range []string{"", "playback_id=42", "started_unix_ms=1234", "playback_id=0&started_unix_ms=1",
		"playback_id=1&started_unix_ms=-2", "playback_id=18446744073709551616&started_unix_ms=1",
		query + "&playback_id=42", query + "&started_unix_ms=1234", query + "&source=cam", query + "&%xx",
		"playback_id=1&started_unix_ms=" + strings.Repeat("0", 128) + "1"} {
		get(s.code, invalid, false, false, 400)
	}
	if reads != 0 {
		t.Fatal("malformed requests read the playback snapshot")
	}
	for _, code := range []string{s.code, s.readOnlyCode} {
		body := get(code, query, false, false, 200)
		var observation status.TCPObservation
		want := status.TCPObservation{PlaybackID: 42, StartedUnixMS: 1234, State: "inactive"}
		if json.Unmarshal(body, &observation) != nil || observation != want || bytes.Contains(body, []byte("local-only")) {
			t.Fatal("UDP playback returned a TCP sample or leaked routing details")
		}
	}
}

func TestGBPlaybackHTTPBoundary(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = gbPlaybackReader
	for _, tc := range []struct {
		name, auth, origin, content, body string
		want                              int
	}{
		{"authenticated", "Bearer " + s.code, s.Address(), "application/json", "{}", 409},
		{"untrusted", "", s.Address(), "application/json", "{}", 401},
		{"read only", "Bearer " + gbPlaybackReader, s.Address(), "application/json", "{}", 403},
		{"cross origin", "Bearer " + s.code, "http://localhost:1", "application/json", "{}", 403},
		{"missing origin", "Bearer " + s.code, "", "application/json", "{}", 403},
		{"invalid media type", "Bearer " + s.code, s.Address(), "text/plain", "{}", 403},
		{"unknown JSON field", "Bearer " + s.code, s.Address(), "application/json", "{\"extra\":false}", 400},
		{"second JSON body", "Bearer " + s.code, s.Address(), "application/json", "{}{}", 400},
		{"too large", "Bearer " + s.code, s.Address(), "application/json", "{}" + strings.Repeat(" ", 32<<10), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := localRequest(s, gbPlaybackAPI, []byte(tc.body))
			req.Header.Set("Authorization", tc.auth)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Content-Type", tc.content)
			response := httptest.NewRecorder()
			s.ServeHTTP(response, req)
			if response.Code != tc.want {
				t.Fatalf("got %d, want %d", response.Code, tc.want)
			}
		})
	}
	response := httptest.NewRecorder()
	s.ServeHTTP(response, localRequest(s, gbPlaybackAPI, nil))
	if response.Code != 403 {
		t.Fatal("GET reached playback control")
	}
}

func startGBPlaybackEditor(t *testing.T) *Server {
	return startGBPlaybackEditorWith(t, nil)
}

func startGBPlaybackEditorWith(t *testing.T, prepare func(*Server, *config.Config)) *Server {
	t.Helper()
	s := testEditor(t)
	s.readOnlyCode = gbPlaybackReader
	registrar, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registrar.Close() })
	listener, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listenAddress := listener.LocalAddr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	// Keep registration pending while exercising media admission through an
	// actual listener. Lease renewal and Catalog are covered by SIP wire tests.
	target := config.Platform{ID: "primary", DeviceID: "device-one", ChannelID: "device-one", Server: registrar.LocalAddr().String(), ServerID: "registrar", Domain: "example", Username: "local-user", Password: "local-fixture"}
	second := target
	second.ID, second.DeviceID, second.ChannelID, second.PlaybackPaused = "backup", "device-two", "device-two", true
	active := config.Config{LogLevel: "error", SIP: config.SIPConfig{ListenAddress: listenAddress, AdvertisedIP: "127.0.0.1", RTPListenIP: "127.0.0.1"}, Sources: []config.Source{
		{ID: "cam", URL: "rtsp://127.0.0.1:1/cam", OnDemand: true, Targets: []config.Platform{target, second}},
	}}
	if prepare != nil {
		prepare(s, &active)
	}
	raw, err := yaml.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, cfg, "loopback-gb-playback", app.Options{Serve: s.Run})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("gateway did not stop")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		readCtx, cancelRead := context.WithTimeout(ctx, 250*time.Millisecond)
		result, err := readGBPlaybackStatus(readCtx, s)
		cancelRead()
		if err == nil && result.Running && len(result.Sources) >= 1 && len(result.Sources[0].Targets) == 2 {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("GB playback editor startup: %v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func readGBPlaybackStatus(ctx context.Context, s *Server) (status.Snapshot, error) {
	var result status.Snapshot
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Address()+"/api/status", nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+s.code)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result, fmt.Errorf("status endpoint returned %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return result, err
	}
	return result, nil
}

func TestGBPlaybackHTTPLiveGateway(t *testing.T) {
	s := startGBPlaybackEditor(t)
	read := func() []status.Target {
		t.Helper()
		snapshot, err := readGBPlaybackStatus(t.Context(), s)
		if err != nil || len(snapshot.Sources) != 1 || len(snapshot.Sources[0].Targets) != 2 {
			t.Fatalf("read live targets: %v", err)
		}
		return snapshot.Sources[0].Targets
	}
	before := read()
	a, b := before[0], before[1]
	command := app.GBPlaybackCommand{Source: "cam", Action: "pause", Targets: []app.GBPlaybackTarget{
		{ID: a.ID, DeviceID: a.DeviceID, Revision: a.PlaybackRevision},
		{ID: b.ID, DeviceID: b.DeviceID, Revision: a.PlaybackRevision},
	}}
	post := func(cmd app.GBPlaybackCommand, want int) []byte {
		t.Helper()
		request, _ := json.Marshal(cmd)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, localRequest(s, gbPlaybackAPI, request))
		if response.Code != want || bytes.Contains(response.Body.Bytes(), []byte("local-fixture")) {
			t.Fatalf("playback command status %d, want %d", response.Code, want)
		}
		return response.Body.Bytes()
	}
	post(command, 409)
	command.Targets[1].Revision = b.PlaybackRevision
	command.Source = "another-source"
	post(command, 422)
	command.Source = "cam"
	var result struct{ Targets []app.GBPlaybackTargetState }
	if err := json.Unmarshal(post(command, 200), &result); err != nil || len(result.Targets) != 2 || !result.Targets[0].PlaybackPaused || !result.Targets[1].PlaybackPaused || result.Targets[0].PlaybackPausedDefault || !result.Targets[1].PlaybackPausedDefault {
		t.Fatal("whole-batch result disagrees with policy defaults")
	}
	post(command, 409)
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := read()
		if got[0].GBPlaybackPolicy == result.Targets[0].GBPlaybackPolicy && got[1].GBPlaybackPolicy == result.Targets[1].GBPlaybackPolicy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runtime status did not catch up with control result")
		}
		time.Sleep(15 * time.Millisecond)
	}
	loaded, err := config.Load(s.path)
	if err != nil || loaded.Sources[0].Targets[0].PlaybackPaused || !loaded.Sources[0].Targets[1].PlaybackPaused {
		t.Fatal("runtime control changed saved defaults")
	}
}

func TestGBPlaybackBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_GB_PLAYBACK_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_GB_PLAYBACK_BROWSER=1 to run the real-browser integration")
	}
	runGBPlaybackBrowser(t, startGBPlaybackEditor(t))
}

func runGBPlaybackBrowser(t *testing.T, s *Server, extra ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	script := filepath.Join("..", "..", "scripts", "gb-playback-smoke.cjs")
	command := exec.CommandContext(ctx, "node", append([]string{script}, extra...)...)
	command.Env = append(os.Environ(), "STREAMBRIDGE_LIVE_URL="+s.Address(), "STREAMBRIDGE_LIVE_CODE="+s.code, "STREAMBRIDGE_VIEWER_CODE="+s.readOnlyCode)
	output, err := command.CombinedOutput()
	message := strings.NewReplacer(s.code, "[redacted]", s.readOnlyCode, "[redacted]").Replace(string(output))
	if err != nil {
		t.Fatalf("GB playback browser: %v\n%s", err, message)
	}
	t.Log(strings.TrimSpace(message))
}
