package editor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

func testEditor(t *testing.T) *Server {
	t.Helper()
	server, err := Listen(filepath.Join(t.TempDir(), "gateway.local.yaml"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return server
}

func localRequest(s *Server, path string, data []byte) *http.Request {
	method := http.MethodGet
	if data != nil {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, s.Address()+path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+s.Code())
	req.Header.Set("Origin", s.Address())
	req.Header.Set("Content-Type", "application/json")
	return req
}

func api(t *testing.T, s *Server, path string, doc *document, want int) []byte {
	t.Helper()
	var body []byte
	if doc != nil {
		var err error
		body, err = json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/"+path, body))
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: got status %d, want %d and no-store", path, w.Code, want)
	}
	for _, secret := range []string{s.Code(), "hidden-", "resolved-"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s disclosed confidential data", path)
		}
	}
	return w.Body.Bytes()
}

func current(t *testing.T, s *Server) document {
	t.Helper()
	var d document
	if err := json.Unmarshal(api(t, s, "config", nil, 200), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func exampleSource(id string) config.Source {
	return config.Source{ID: id, URL: "${CAMERA_URL}", Targets: []config.Platform{{ID: "out", Server: "127.0.0.1:5061", ServerID: "server", Domain: "test", DeviceID: id, ChannelID: id, Username: "${GB_USER}", Password: "${GB_PASSWORD}"}}}
}

func TestEditRawTemplateAndKeepCredentialsOnDelete(t *testing.T) {
	s := testEditor(t)
	t.Setenv("GB_USER", "resolved-user")
	t.Setenv("GB_PASSWORD", "resolved-password")
	a, b := exampleSource("a"), exampleSource("b")
	a.URL = "rtsp://hidden-a.invalid/stream"
	b.URL = "rtsp://hidden-b.invalid:${RTSP_PORT}/stream"
	b.ONVIF = config.ONVIFConfig{Endpoint: "https://camera.invalid/device", Username: "hidden-control", Password: "hidden-onvif"}
	b.Targets = append(b.Targets, b.Targets[0])
	b.Targets[0].Password = "hidden-unused"
	b.Targets[1].ID = "second"
	b.Targets[1].DeviceID = "other"
	b.Targets[1].ChannelID = "other"
	b.Targets[1].Password = "hidden-correct"
	before := config.Config{SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{a, b}}
	raw, err := yaml.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	if len(d.Config.Sources) != 2 || len(d.Config.Sources[1].ONVIF.Stored) != 2 || d.Config.Sources[1].Targets[1].Username != "${GB_USER}" {
		t.Fatal("missing masked fields or literal environment reference")
	}
	api(t, s, "validate", &d, 200)
	d.Config.Sources = d.Config.Sources[1:]
	src := &d.Config.Sources[0]
	src.ID = "renamed"
	src.Targets = src.Targets[1:]
	src.Targets[0].ID = "renamed-target"
	src.OnDemand = true
	src.QueueMaxMS = 200
	src.PSMuxRateKbps = 64000
	out := api(t, s, "export", &d, 200)
	if !bytes.Contains(out, []byte("${CAMERA_1_RTSP_URL}")) || !bytes.Contains(out, []byte("${GB_USER}")) || !bytes.Contains(out, []byte("${CAMERA_1_GB_1_PASSWORD}")) || !bytes.Contains(out, []byte("${CAMERA_1_ONVIF_USERNAME}")) {
		t.Fatal("export missing environment references")
	}
	check, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(raw, check) {
		t.Fatal("validation or export modified disk")
	}
	api(t, s, "save", &d, 200)
	saved, revision, err := s.read()
	if err != nil || revision == d.Revision || len(saved.Sources) != 1 {
		t.Fatal("unexpected saved document")
	}
	got := saved.Sources[0]
	if got.URL != b.URL || got.ONVIF != b.ONVIF || len(got.Targets) != 1 || got.Targets[0].Password != "hidden-correct" || got.Targets[0].Username != "${GB_USER}" || !got.OnDemand || got.QueueMaxMS != 200 || got.PSMuxRateKbps != 64000 {
		t.Fatal("saved source lost its identity, credentials or settings")
	}
	api(t, s, "save", &d, 409)
	d = current(t, s)
	d.Config.Sources[0].ONVIF = onvifView{}
	d.Config.Sources[0].Targets[0].Password = "${GB_PASSWORD}"
	api(t, s, "save", &d, 200)
	saved, _, err = s.read()
	if err != nil || saved.Sources[0].ONVIF != (config.ONVIFConfig{}) || saved.Sources[0].Targets[0].Password != "${GB_PASSWORD}" {
		t.Fatal("failed to drop ONVIF or replace GB credentials")
	}
}

func TestEditorNewFileAndConcurrentRevision(t *testing.T) {
	s := testEditor(t)
	d := current(t, s)
	if d.Revision != "new" || d.Config.SIP.ListenAddress != "127.0.0.1:5060" {
		t.Fatal("unsafe new listener default")
	}
	d.Config.Sources = mask(config.Config{Sources: []config.Source{exampleSource("a"), exampleSource("b")}}, "").Config.Sources
	for i := range d.Config.Sources {
		src := &d.Config.Sources[i]
		src.Key = ""
		src.Targets[0].Key = ""
	}
	api(t, s, "save", &d, 200)
	info, err := os.Stat(s.path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("new config is not private")
	}
	d = current(t, s)
	d.Config.Sources[1].Targets[0].Key = "1/1"
	api(t, s, "save", &d, 400)
	d = current(t, s)
	d.Config.Sources[1].Targets[0].RegistrationID = "a"
	api(t, s, "save", &d, 400)
	d = current(t, s)
	d.Config.Sources[0].QueueSize = 1025
	api(t, s, "validate", &d, 400)
	d.Config.Sources[0].QueueSize = 32
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, localRequest(s, "/api/save", body))
			codes <- w.Code
		})
	}
	group.Wait()
	first, second := <-codes, <-codes
	if (first != 200 || second != 409) && (first != 409 || second != 200) {
		t.Fatalf("concurrent save statuses %d and %d", first, second)
	}
	d = current(t, s)
	if err := os.WriteFile(s.path, []byte("# changed externally\nsources: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	api(t, s, "save", &d, 409)
	if files, err := os.ReadDir(filepath.Dir(s.path)); err != nil || len(files) != 1 {
		t.Fatal("unexpected staging file left behind")
	}
}

func TestEditorPreviewContainsOnlyPathsAndRestartFlag(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{exampleSource("camera")}}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	d := current(t, s)
	d.Config.Sources[0].QueueSize = 32
	d.Config.Sources[0].Targets[0].ID = "changed"
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/preview", body))
	if w.Code != 200 {
		t.Fatalf("preview status %d: %s", w.Code, w.Body.String())
	}
	var preview struct {
		Changes []struct{ Path, Kind string }
		Restart bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Restart {
		t.Fatal("ordinary source and target edits require no restart")
	}
	seenQueue, seenTarget := false, false
	for _, change := range preview.Changes {
		if strings.Contains(change.Path, "queue_size") {
			seenQueue = true
		}
		if strings.Contains(change.Path, "targets") && strings.Contains(change.Path, "id") {
			seenTarget = true
		}
	}
	if !seenQueue || !seenTarget {
		t.Fatalf("missing change paths: %+v", preview.Changes)
	}
	if strings.Contains(w.Body.String(), "resolved-password") || strings.Contains(w.Body.String(), "hidden-") {
		t.Fatal("preview exposed credentials")
	}
}

func TestEditorAccessAndInputChecks(t *testing.T) {
	s := testEditor(t)
	if !strings.HasPrefix(s.Address(), "http://127.0.0.1:") || s.Code() == "" {
		t.Fatal("expected authenticated loopback listener")
	}
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		code   int
	}{
		{"authorization", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"host", func(r *http.Request) { r.Host = "other.invalid" }, 403},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") }, 403},
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		{"type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 403},
	} {
		r := localRequest(s, "/api/save", []byte("{}"))
		tc.change(r)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s: got %d", tc.name, w.Code)
		}
	}
	for _, data := range []string{`{"extra":true}`, `{} {}`} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/save", []byte(data)))
		if w.Code != 400 {
			t.Errorf("bad JSON got %d", w.Code)
		}
	}
	s.snapshot = func() status.Snapshot { return status.Snapshot{Running: true} }
	if !bytes.Contains(api(t, s, "status", nil, 200), []byte(`"running":true`)) {
		t.Fatal("missing live snapshot")
	}
	statusBody := api(t, s, "status", nil, 200)
	if bytes.Contains(statusBody, []byte(`"filter_enabled":true`)) == app.LiteWeb {
		t.Fatal("workbench build capabilities are inconsistent")
	}
	for _, bad := range []string{"unknown: hidden-unknown", "sources: []\n---\nsources: []", "sources: [{onvif: {endpoint: 'http://hidden-login@example.invalid/device'}}]"} {
		if err := os.WriteFile(s.path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		api(t, s, "config", nil, 400)
	}
}

func TestRuntimeEndpointsRequireAuthenticatedGateway(t *testing.T) {
	s := testEditor(t)
	for _, path := range []string{"health", "metrics", "diagnostics", "preview", "reload"} {
		r := localRequest(s, "/api/"+path, nil)
		r.Header.Del("Authorization")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s available without authorization", path)
		}
	}
	api(t, s, "preview", &document{Revision: "new"}, 400)
	api(t, s, "reload", &document{Revision: "new"}, 400)
	monitor := status.NewMonitor(time.Now(), 5, nil)
	s.gateway = &app.Gateway{Monitor: monitor}
	s.snapshot = monitor.Current
	monitor.Record(time.Now(), status.Snapshot{Running: true, Sources: []status.Source{{ID: "demo", State: "idle"}}})
	api(t, s, "health", nil, 200)
	api(t, s, "preview?source=missing", nil, 409)
	monitor.Record(time.Now(), status.Snapshot{Running: true, Sources: []status.Source{{ID: "demo", State: "retrying"}}})
	api(t, s, "health", nil, 503)
	if !bytes.Contains(api(t, s, "metrics", nil, 200), []byte("streambridge_healthy 0")) {
		t.Fatal("health mismatch")
	}
	var report status.Diagnostics
	if err := json.Unmarshal(api(t, s, "diagnostics", nil, 200), &report); err != nil || len(report.Samples) != 2 || len(report.Incident) != 2 {
		t.Fatal("missing diagnostics", err)
	}
	api(t, s, "reload", &document{Revision: "outdated"}, 409)
}
