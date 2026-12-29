package editor

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/app"
)

// ServeHTTP needs only the listener address to check Host and Origin.
type detectionListener struct{ net.Listener }

func (detectionListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 10001}
}

func TestDetectionsEndpoint(t *testing.T) {
	s := &Server{listener: detectionListener{}, code: "local-test-only"}
	const box = `{"x":0,"y":10,"width":20,"height":30}`
	const command = `{"source":"test-camera","filter_id":"main","boxes":[` + box + `]}`
	check := func(r *http.Request, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "test-camera") || strings.Contains(w.Body.String(), s.code) {
			t.Fatalf("status %d, want %d with no-store and no reflection, body %s", w.Code, want, w.Body.String())
		}
	}
	request := func(body string) *http.Request {
		return localRequest(s, "/api/detections", []byte(body))
	}
	check(request(command), 409)
	s.gateway = &app.Gateway{}
	r := request(command)
	r.Header.Del("Authorization")
	check(r, 401)
	r = request(command)
	r.Header.Del("Origin")
	check(r, 403)
	r = request(command)
	r.Header.Set("Origin", "http://other.invalid")
	check(r, 403)
	r = request(command)
	r.Header.Set("Content-Type", "text/plain")
	check(r, 403)
	check(localRequest(s, "/api/detections", nil), 403)
	check(request(command), 409) // no source available
	if app.Lite {
		check(request("{}"), 409)
		return
	}
	for _, malformed := range []string{
		command + "{}", command + strings.Repeat(" ", 4096),
		`{"source":"test-camera","filter_id":"main"}`,
		`{"source":"test-camera","filter_id":"main","boxes":null}`,
		`{"source":"test-camera","filter_id":"main","ttl_seconds":null,"boxes":[]}`,
		strings.Replace(command, `"x":0,`, "", 1),
		strings.Replace(command, `"x":0`, `"x":null`, 1),
		strings.Replace(command, `"y":10`, `"y":1.5`, 1),
		strings.Replace(command, `"height":30`, `"height":"30"`, 1),
		strings.Replace(command, `"x":0`, `"x":0,"type":"mask"`, 1),
	} {
		check(request(malformed), 400)
	}
	for _, invalid := range []string{
		`{"source":"test-camera","filter_id":"main","snapshot":true,"boxes":[]}`,
		`{"source":"test-camera","filter_id":"main","ttl_seconds":0,"boxes":[]}`,
		strings.Replace(command, box, strings.Repeat(box+",", 8)+box, 1),
		strings.Replace(command, `"x":0`, `"x":8192`, 1),
		strings.Replace(command, `"width":20`, `"width":1`, 1),
		strings.Replace(command, `"boxes":[`, `"sample_token":null,"boxes":[`, 1),
		strings.Replace(command, `"boxes":[`, `"sample_token":"deadbeef","boxes":[`, 1),
		strings.Replace(command, `"x":0`, `"x":0,"track_id":"object-1"`, 1),
	} {
		check(request(invalid), 422)
	}
}

func TestDetectionStatusStreamPermissions(t *testing.T) {
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	s.readOnlyCode = "detection-reader-test"
	s.accounts = []monitorAccount{
		{Role: "viewer", Code: "preview-grant-test", Streams: []string{"test/filtered", "test#channel"}},
		{Role: "observer", Code: "observation-test", Streams: []string{"test/filtered"}},
		{Role: "integration", Code: "integration-test", Streams: []string{"test/filtered"}},
	}
	check := func(code, path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := localRequest(s, path, nil)
		r.Header.Set("Authorization", "Bearer "+code)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s got %d, want %d", path, w.Code, want)
		}
		return w
	}
	const route = "/api/detections/status"
	const query = route + "?source=test%2Ffiltered"
	for _, code := range []string{s.Code(), s.readOnlyCode, s.accounts[0].Code} {
		w := check(code, query, 200)
		var status app.PreviewDetections
		if json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Stream != "test/filtered" || status.State != "unavailable" || status.Reason != "not_supported" || status.Boxes == nil {
			t.Fatal("invalid detection status projection")
		}
	}
	check("", query, 401)
	for _, account := range s.accounts[1:] {
		check(account.Code, query, 403)
	}
	for _, target := range []string{"", "?source=test", "?source=test%2Fsibling", "?source=test%2Ffiltered&source=test", "?source=test%2Ffiltered%2Fextra"} {
		check(s.accounts[0].Code, route+target, 403)
	}
	check(s.accounts[0].Code, route+"?source=test%23channel", 200)
	check(s.Code(), route+"?source=test&source=other", 400)
	const sample = "/api/snapshot?source=test%2Ffiltered&detection_sample=1"
	check(s.accounts[0].Code, sample, 403)
	check(s.readOnlyCode, sample, 403)
	check(s.Code(), sample+"&detection_sample=1", 400)
}
