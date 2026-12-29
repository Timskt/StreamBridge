package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
)

func TestAppearanceSimulationAuthenticationAndLimits(t *testing.T) {
	server := testEditor(t)
	server.readOnlyCode = "read-only-appearance-test"
	const path = "/api/appearance/simulate"
	const valid = `{"rule":{"id":"sensor","mode":"variable","variable":{"key":"business:threshold","operator":"gt","value":"9007199254740992"}},"at":"2026-12-29T08:00:00Z","variable":9007199254740993}`
	const probe = `{"rule":{"id":"sensor","mode":"variable","variable":{"key":"business:threshold","operator":"eq","value":"test-literal"}},"variable":"sample-not-for-response"}`
	for _, tc := range []struct {
		name, body string
		change     func(*http.Request)
		want       int
	}{
		{"valid", valid, nil, http.StatusOK},
		{"no sample echo", probe, nil, http.StatusOK},
		{"unauthenticated", valid, func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"read only", valid, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+server.readOnlyCode) }, http.StatusForbidden},
		{"cross origin", valid, func(r *http.Request) { r.Header.Set("Origin", "http://untrusted.example") }, http.StatusForbidden},
		{"no origin", valid, func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden},
		{"type", valid, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusForbidden},
		{"unknown field", `{"rule":{},"unknown":true}`, nil, http.StatusBadRequest},
		{"trailing object", valid + "{}", nil, http.StatusBadRequest},
		{"body too large", "{" + strings.Repeat(" ", 16<<10) + "}", nil, http.StatusBadRequest},
		{"variable too large", strings.Replace(valid, "9007199254740993", `"`+strings.Repeat("a", 4100)+`"`, 1), nil, http.StatusUnprocessableEntity},
		{"invalid calendar", `{"rule":{"id":"calendar","mode":"calendar"}}`, nil, http.StatusUnprocessableEntity},
		{"outside time range", strings.Replace(valid, "2026-", "1900-", 1), nil, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := localRequest(server, path, []byte(tc.body))
			if tc.change != nil {
				tc.change(r)
			}
			w := httptest.NewRecorder()
			server.ServeHTTP(w, r)
			want := tc.want
			if app.Lite && want != http.StatusUnauthorized && tc.name != "read only" && tc.name != "cross origin" {
				want = http.StatusConflict
			}
			if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("response %d want %d: %s", w.Code, want, w.Body.String())
			}
			for _, private := range []string{server.Code(), server.readOnlyCode, "sample-not-for-response", "9007199254740993", "business:threshold"} {
				if strings.Contains(w.Body.String(), private) {
					t.Fatal("simulation reflected request data")
				}
			}
			if want == http.StatusOK {
				var preview appearancePreview
				if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || !preview.InWindow || preview.Matches == nil || *preview.Matches != (tc.name == "valid") || preview.Next == nil || len(preview.Next) != 0 {
					t.Fatalf("invalid exact comparison response: %s", w.Body.String())
				}
			}
		})
	}
}

func TestAppearanceSimulationNextWeekdayWithoutGateway(t *testing.T) {
	if app.Lite {
		t.Skip("appearance rules require Standard")
	}
	server := testEditor(t)
	const data = `{"rule":{"id":"weekday","mode":"interval","interval_seconds":1800,"duration_seconds":60,"calendar":{"time_zone":"Asia/Shanghai","start":"09:00","end":"18:00","days":["mon","tue","wed","thu","fri"]}},"at":"2026-12-25T09:59:59Z"}`
	w := httptest.NewRecorder()
	server.ServeHTTP(w, localRequest(server, "/api/appearance/simulate", []byte(data)))
	var preview appearancePreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); w.Code != http.StatusOK || err != nil || !preview.InWindow || len(preview.Next) != 6 {
		t.Fatalf("calendar simulation: %s", w.Body.String())
	}
	for index, expected := range []time.Time{
		time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 28, 1, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC),
	} {
		if !preview.Next[index].Equal(expected) {
			t.Fatalf("occurrence %d at %s, want %s", index, preview.Next[index], expected)
		}
	}
}
