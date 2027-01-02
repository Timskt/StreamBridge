package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestAppearanceWorkbenchAuthorization(t *testing.T) {
	if app.Lite {
		t.Skip("appearance rules require Standard")
	}
	server := testEditor(t)
	server.readOnlyCode = rand.Text()
	viewer := monitorAccount{ID: "watch", Role: "viewer", Code: rand.Text(), Streams: []string{"camera"}}
	observer := monitorAccount{ID: "observe", Role: "observer", Code: rand.Text(), Streams: []string{"camera"}}
	accounts, err := json.Marshal([]monitorAccount{viewer, observer})
	if err != nil || server.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("could not configure monitoring accounts")
	}
	cfg := historyLocalConfig(t)
	cfg.Sources[0].RTSPOutputs[0].Filter = "graphics"
	cfg.Filters = []config.Filter{{ID: "graphics", Appearance: &config.AppearanceRule{ID: "notice", Mode: "manual", DurationSeconds: 10}}}
	stopHistoryGateway(t, server, historyYAML(t, cfg))
	const root = "/api/appearance"
	const query = root + "?source=camera&filter=graphics"
	const pause = `{"source":"camera","filter":"graphics","rule":"notice","action":"pause"}`
	for _, tt := range []struct {
		name, path, body, code, origin string
		want                           int
		paused                         bool
	}{
		{"unauthenticated", query, "", "", "", http.StatusUnauthorized, false},
		{"anonymous write", root, pause, "", "", http.StatusUnauthorized, false},
		{"cross origin read", query, "", server.Code(), "http://untrusted.example", http.StatusForbidden, false},
		{"cross origin write", root, pause, server.Code(), "http://untrusted.example", http.StatusForbidden, false},
		{"missing origin write", root, pause, server.Code(), "missing", http.StatusForbidden, false},
		{"viewer read", query, "", viewer.Code, "", http.StatusForbidden, false},
		{"viewer write", root, pause, viewer.Code, "", http.StatusForbidden, false},
		{"observer read", query, "", observer.Code, "", http.StatusForbidden, false},
		{"observer write", root, pause, observer.Code, "", http.StatusForbidden, false},
		{"read only write", root, pause, server.readOnlyCode, "", http.StatusForbidden, false},
		{"read only read", query, "", server.readOnlyCode, "", http.StatusOK, false},
		{"editor write", root, pause, server.Code(), "", http.StatusOK, true},
		{"read only sees change", query, "", server.readOnlyCode, "", http.StatusOK, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var payload []byte
			if tt.body != "" {
				payload = []byte(tt.body)
			}
			r := localRequest(server, tt.path, payload)
			if tt.code == "" {
				r.Header.Del("Authorization")
			} else {
				r.Header.Set("Authorization", "Bearer "+tt.code)
			}
			switch tt.origin {
			case "missing":
				r.Header.Del("Origin")
			case "":
			default:
				r.Header.Set("Origin", tt.origin)
			}
			w := httptest.NewRecorder()
			server.ServeHTTP(w, r)
			if w.Code != tt.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("response %d want %d", w.Code, tt.want)
			}
			if w.Code == http.StatusOK {
				var result struct {
					Current   app.DirectorStatus `json:"current"`
					SampledAt time.Time          `json:"sampled_at"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.SampledAt.IsZero() ||
					len(result.Current.Appearances) != 1 || (result.Current.Appearances[0].State == "paused") != tt.paused {
					t.Fatalf("unexpected rule state with expected paused=%t: %s", tt.paused, w.Body.String())
				}
			}
		})
	}
}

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

func TestAppearanceSimulationLiveDuration(t *testing.T) {
	if app.Lite {
		t.Skip("appearance rules require Standard")
	}
	server := testEditor(t)
	const path = "/api/appearance/simulate"
	const rule = `{"id":"live-notice","mode":"live_duration","playback":"once","live_duration":{"after_seconds":3600}}`
	const interval = `{"id":"live-notice","mode":"live_duration","playback":"once","live_duration":{"after_seconds":3600,"repeat":"interval","interval_seconds":7200,"max_runs":2}}`
	after := strings.Replace(interval, `"interval"`, `"after_finish"`, 1)
	for _, tc := range []struct {
		name, rule, sample, state string
		threshold, remaining      int
	}{
		{"default sample", rule, "", "waiting", 3600, 3600},
		{"first countdown", rule, `,"live_duration":{"elapsed_seconds":3540}`, "waiting", 3600, 60},
		{"first threshold", rule, `,"live_duration":{"elapsed_seconds":3600}`, "ready", 3600, 0},
		{"once playing", rule, `,"live_duration":{"runs":1,"active":true}`, "active_playback", 0, -1},
		{"once finished", rule, `,"live_duration":{"runs":1}`, "max_runs", 0, -1},
		{"interval playing", interval, `,"live_duration":{"runs":1,"elapsed_seconds":7200,"active":true}`, "active_playback", 7200, 0},
		{"interval waiting", interval, `,"live_duration":{"runs":1,"elapsed_seconds":60}`, "waiting", 7200, 7140},
		{"interval ready", interval, `,"live_duration":{"runs":1,"elapsed_seconds":7300}`, "ready", 7200, 0},
		{"after finish playing", after, `,"live_duration":{"runs":1,"active":true}`, "active_playback", 7200, -1},
		{"after finish waiting", after, `,"live_duration":{"runs":1,"elapsed_seconds":2}`, "waiting", 7200, 7198},
		{"limit reached", after, `,"live_duration":{"runs":2}`, "max_runs", 0, -1},
		{"negative live time", rule, `,"live_duration":{"elapsed_seconds":-1}`, "", 0, -1},
		{"excessive live time", rule, `,"live_duration":{"elapsed_seconds":604801}`, "", 0, -1},
		{"excessive runs", rule, `,"live_duration":{"runs":1000001}`, "", 0, -1},
		{"playing without activation", rule, `,"live_duration":{"active":true}`, "", 0, -1},
		{"cannot set wall clock", rule, `,"at":"2026-12-28T07:45:00Z"`, "", 0, -1},
		{"cannot simulate variable", rule, `,"variable":58`, "", 0, -1},
		{"sample needs duration mode", `{"id":"regular","mode":"manual"}`, `,"live_duration":{"elapsed_seconds":30}`, "", 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			data := `{"rule":` + tc.rule + `,"video":true` + tc.sample + "}"
			server.ServeHTTP(w, localRequest(server, path, []byte(data)))
			if tc.state == "" {
				if w.Code != http.StatusUnprocessableEntity {
					t.Fatalf("invalid simulation accepted: %d", w.Code)
				}
				return
			}
			var preview appearancePreview
			if err := json.Unmarshal(w.Body.Bytes(), &preview); w.Code != http.StatusOK || err != nil || len(preview.Next) != 0 || preview.LiveDuration == nil {
				t.Fatalf("invalid response: %d %s", w.Code, w.Body.String())
			}
			result := preview.LiveDuration
			if result.State != tc.state || result.ThresholdSeconds != tc.threshold ||
				(tc.remaining < 0 && result.RemainingSeconds != nil) ||
				(tc.remaining >= 0 && (result.RemainingSeconds == nil || *result.RemainingSeconds != tc.remaining)) {
				t.Fatalf("incorrect trigger status: %s", w.Body.String())
			}
		})
	}
}
