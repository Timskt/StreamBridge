package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/app"
)

func TestAppearanceGroupSimulation(t *testing.T) {
	if app.Lite {
		t.Skip("appearance rules require Standard")
	}
	server := testEditor(t)
	const rule = `{"id":"announce","mode":"variable","calendar":{"time_zone":"Asia/Shanghai","start":"09:00","end":"18:00","days":["mon"]},"variable":{"all":[{"key":"camera:status","operator":"eq","value":"on"},{"any":[{"key":"business:count","operator":"gt","value":"9007199254740992"},{"not":{"key":"web:mode","operator":"eq","value":"quiet"}}]}]}}`
	const sample = `"variables":{"camera:status":"on","business:count":9007199254740993}`
	for _, tc := range []struct {
		name, input string
		matched     bool
		status      int
	}{
		{"exact match", sample, true, 200},
		{"empty", `"variables":{}`, false, 200},
		{"expired", `"variables":{"camera:status":"on"}`, false, 200},
		{"wrong type", `"variables":{"camera:status":"on","business:count":"9007199254740993","web:mode":{}}`, false, 200},
		{"not matched", `"variables":{"camera:status":"on","web:mode":"active"}`, true, 200},
		{"outside", sample, false, 200},
		{"extra", `"variables":{"business:other":"sample-not-for-response"}`, false, 422},
		{"mix", sample + `,"variable":true`, false, 422},
		{"scalar", `"variable":true`, false, 422},
		{"oversized", `"variables":{"camera:status":"` + strings.Repeat("x", 4095) + `"}`, false, 422},
		{"wrong mode", `"variables":{}`, false, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rule
			if tc.name == "wrong mode" {
				r = `{"id":"manual","mode":"manual"}`
			}
			at := "2026-12-28T09:00:00+08:00"
			if tc.name == "outside" {
				at = "2026-12-28T18:00:00+08:00"
			}
			request := `{"rule":` + r + `,"at":"` + at + `",` + tc.input + "}"
			w := httptest.NewRecorder()
			server.ServeHTTP(w, localRequest(server, "/api/appearance/simulate", []byte(request)))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
			for _, private := range []string{"9007199254740993", "business:", "camera:", "web:", "sample-not-for-response"} {
				if strings.Contains(w.Body.String(), private) {
					t.Fatal("sample reflected in response")
				}
			}
			if w.Code == http.StatusOK {
				var result appearancePreview
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Matches == nil || *result.Matches != tc.matched || (tc.name == "outside") == result.InWindow {
					t.Fatalf("unexpected match or calendar state: %s", w.Body.String())
				}
			}
		})
	}
}
