package editor

import (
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
	} {
		check(request(invalid), 422)
	}
}
