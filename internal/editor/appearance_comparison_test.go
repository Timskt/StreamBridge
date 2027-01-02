package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestAppearanceComparisonArbitration(t *testing.T) {
	at := time.Date(2026, 12, 28, 9, 0, 0, 123456789, time.UTC)
	layer := func(id, mode string) config.FilterLayer {
		return config.FilterLayer{Type: "text", Text: "synthetic", Appearance: &config.AppearanceRule{ID: id, Mode: mode}}
	}
	point := layer("point", "once")
	point.Appearance.StartAt, point.Appearance.DurationSeconds = at.Format(time.RFC3339Nano), 10
	condition := layer("sensor", "variable")
	condition.Appearance.Variable = &config.AppearanceCondition{Key: "business:count", Operator: "gt", Value: "9007199254740992"}
	condition.Appearance.DebounceMS = 500
	lower := layer("lower", "manual")
	winner := layer("winning", "live_start")
	winner.Appearance.DurationSeconds = 10
	base := layer("base-text", "always")
	hidden := layer("disabled", "always")
	hidden.Disabled = true
	calendarLayer := layer("calendar-overlay", "always")
	upper := config.FilterLayer{Type: "image", File: "card.png", FullFrame: true,
		Appearance: &config.AppearanceRule{ID: "media", Mode: "event", Event: "card", DurationSeconds: 20}}
	gate := config.AppearanceRule{ID: "master", Mode: "manual"}
	filter := config.Filter{ID: "demo", Appearance: &gate, Layers: []config.FilterLayer{base, point, condition, hidden},
		Scenes: []config.FilterScene{{Schedule: config.Schedule{TimeZone: "UTC", Start: "09:00", End: "10:00", Days: []string{"mon"}}, Layers: []config.FilterLayer{calendarLayer}}},
		DirectorScenes: []config.DirectorScene{
			{ID: "a", Audio: "camera", Priority: 10, Layers: []config.FilterLayer{lower}},
			{ID: "b", Audio: "camera", Priority: 10, Appearance: winner.Appearance, Layers: []config.FilterLayer{upper}},
			{ID: "c", Audio: "camera", Priority: 7, Appearance: &config.AppearanceRule{ID: "low-priority", Mode: "always"}, Layers: []config.FilterLayer{{Type: "clock"}}},
			{ID: "d", Audio: "camera", Priority: 20, Appearance: &config.AppearanceRule{ID: "scene-gate", Mode: "manual"}, Layers: []config.FilterLayer{layer("inside-d", "always")}},
		}}
	sample := appearanceComparison{At: at, Filter: filter, FirstFrame: true, Events: []string{"card"}, ManualRules: []string{"lower"},
		Variables: map[string]json.RawMessage{"business:count": []byte("9007199254740993")}}
	check := func(expected map[string]comparedAppearance) appearanceComparisonResult {
		t.Helper()
		result, err := sample.compare()
		if err != nil {
			t.Fatal(err)
		}
		if result.Winner != "b" || len(result.Rules) != 11 || len(result.Scenes) != 4 || result.Scenes[2].State != "scene_suppressed" {
			t.Fatalf("unexpected director comparison: %+v", result)
		}
		for _, value := range result.Rules {
			if want, ok := expected[value.ID]; ok {
				if value.State != want.State || value.Matched != want.Matched || value.BlockedBy != want.BlockedBy {
					t.Errorf("%s got (%v,%q,%q), want (%v,%q,%q)", value.ID, value.Matched, value.State, value.BlockedBy, want.Matched, want.State, want.BlockedBy)
				}
				delete(expected, value.ID)
			}
		}
		if len(expected) != 0 {
			t.Fatalf("missing rows: %v", expected)
		}
		return result
	}
	check(map[string]comparedAppearance{
		"master":           {State: "waiting"},
		"point":            {State: "template_gated", Matched: true, BlockedBy: "master"},
		"calendar-overlay": {State: "template_gated", Matched: true, BlockedBy: "master"},
		"sensor":           {State: "debounce", Matched: true},
		"low-priority":     {State: "scene_suppressed", Matched: true, BlockedBy: "b"},
		"lower":            {State: "scene_suppressed", Matched: true, BlockedBy: "b"},
		"inside-d":         {State: "scene_not_triggered", Matched: true, BlockedBy: "d"},
		"media":            {State: "candidate", Matched: true},
	})
	sample.ManualRules = append(sample.ManualRules, "master")
	check(map[string]comparedAppearance{
		"base-text":        {State: "covered_by_full_frame", Matched: true, BlockedBy: "media"},
		"point":            {State: "covered_by_full_frame", Matched: true, BlockedBy: "media"},
		"calendar-overlay": {State: "candidate", Matched: true},
	})
	sample.At = at.Add(-time.Nanosecond)
	result := check(map[string]comparedAppearance{"point": {State: "waiting"}})
	for _, rule := range result.Rules {
		if rule.ID == "point" && !rule.Next.Equal(at) {
			t.Fatalf("unexpected next point: %s", rule.Next)
		}
	}
	sample.At = at.Add(time.Hour)
	check(map[string]comparedAppearance{"calendar-overlay": {State: "layer_window_closed", Matched: true}})
}

func TestAppearanceComparisonRestoresLayersAfterSampledEOF(t *testing.T) {
	filter := config.Filter{ID: "eof", Layers: []config.FilterLayer{
		{Type: "text", Text: "live", Appearance: &config.AppearanceRule{ID: "live", Mode: "always"}},
		{Type: "video", File: "demo.mp4", FullFrame: true, Appearance: &config.AppearanceRule{ID: "clip", Mode: "manual", Playback: "once"}},
		{Type: "text", Text: "end", Appearance: &config.AppearanceRule{ID: "end", Mode: "after_playback", AfterRule: "clip", DurationSeconds: 5}},
	}}
	sample := appearanceComparison{Filter: filter, At: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC), ManualRules: []string{"clip"}}
	check := func(expected []comparedAppearance) {
		t.Helper()
		result, err := sample.compare()
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Rules) != len(expected) {
			t.Fatalf("unexpected comparison: %+v", result)
		}
		for index, value := range result.Rules {
			if value != expected[index] {
				t.Errorf("got %+v, want %+v", value, expected[index])
			}
		}
	}
	check([]comparedAppearance{
		{ID: "clip", Matched: true, State: "candidate"},
		{ID: "end", State: "waiting"},
		{ID: "live", Matched: true, State: "covered_by_full_frame", BlockedBy: "clip"},
	})
	sample.PlaybackEnded = "clip"
	check([]comparedAppearance{
		{ID: "clip", State: "playback_finished"},
		{ID: "end", Matched: true, State: "candidate"},
		{ID: "live", Matched: true, State: "candidate"},
	})
}

func TestAppearanceComparisonAuthorizationAndBounds(t *testing.T) {
	if app.Lite {
		t.Skip("appearance rules require Standard")
	}
	server := testEditor(t)
	server.readOnlyCode = "test-compare-readonly"
	const path = "/api/appearance/compare"
	const body = `{"at":"2030-10-07T09:00:00+08:00","filter":{"id":"sample","layers":[{"type":"text","text":"synthetic-layer-text","appearance":{"id":"test-filter","mode":"variable","variable":{"key":"business:count","operator":"ne","value":"synthetic-rule-threshold"}}}]},"variables":{"business:count":"synthetic-sample-value"}}`
	for _, test := range []struct {
		name, input string
		edit        func(*http.Request)
		code        int
	}{
		{"valid", body, nil, 200},
		{"missing auth", body, func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"view only", body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+server.readOnlyCode) }, 403},
		{"cross origin", body, func(r *http.Request) { r.Header.Set("Origin", "http://foreign.example") }, 403},
		{"wrong method", body, func(r *http.Request) { r.Method = http.MethodGet }, 403},
		{"oversize body", strings.Repeat(" ", 256<<10) + body, nil, 400},
		{"unknown field", strings.Replace(body, "{", `{"unknown":true,`, 1), nil, 400},
		{"trailing object", body + "{}", nil, 400},
		{"missing timezone", strings.Replace(body, "+08:00", "", 1), nil, 400},
		{"invalid date", strings.Replace(body, "2030-", "1960-", 1), nil, 422},
		{"before UTC lower bound", strings.Replace(body, "2030-10-07T09", "1970-01-01T00", 1), nil, 422},
		{"after UTC upper bound", strings.Replace(body, "2030-", "9998-", 1), nil, 422},
		{"ten fractional digits", strings.Replace(body, "+08:00", ".1234567891+08:00", 1), nil, 422},
		{"decimal comma", strings.Replace(body, "+08:00", ",123+08:00", 1), nil, 422},
		{"invalid offset hour", strings.Replace(body, "+08:00", "+24:00", 1), nil, 422},
		{"invalid offset minute", strings.Replace(body, "+08:00", "+00:60", 1), nil, 422},
		{"unreferenced variable", strings.Replace(body, `"variables":{"business:count"`, `"variables":{"business:other"`, 1), nil, 422},
		{"unreferenced manual rule", strings.Replace(body, "{", `{"manual_rules":["foreign"],`, 1), nil, 422},
		{"oversize sample", strings.Replace(body, "synthetic-sample-value", strings.Repeat("x", 4097), 1), nil, 422},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := localRequest(server, path, []byte(test.input))
			if test.edit != nil {
				test.edit(request)
			}
			w := httptest.NewRecorder()
			server.ServeHTTP(w, request)
			if w.Code != test.code || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("response %d, want %d", w.Code, test.code)
			}
			if strings.Contains(w.Body.String(), "synthetic-") {
				t.Fatal("comparison response contains authored data or sample values")
			}
			if w.Code == 200 {
				var result appearanceComparisonResult
				if json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Rules) != 1 || result.Rules[0].State != "candidate" {
					t.Fatal("synthetic condition did not match")
				}
			}
		})
	}
}

func TestAppearanceComparisonHistoryClock(t *testing.T) {
	if app.Lite {
		t.Skip("appearance rules require Standard")
	}
	server := testEditor(t)
	const path = "/api/appearance/compare"
	const filter = `"filter":{"id":"f","layers":[{"type":"clock","appearance":{"id":"clock","mode":"manual","duration_seconds":15}}]}`
	const base = `{"at":"2030-10-07T09:00:00.123456789+08:00",` + filter + `,"history":[{"at":"2030-10-07T01:00:00.123456788Z","kind":"activated","rule":"clock"},{"at":"2030-10-07T09:00:00.123456788+08:00","kind":"end","rule":"clock","reason":"cancelled"},{"at":"2030-10-07T02:00:00.123456789+01:00","kind":"signal","rule":"clock"}]}`
	const stamp = "2030-10-07T01:00:00.123456788Z"
	for _, test := range []struct {
		name, input string
		code        int
	}{
		{"same instant ordered by input, next by nanosecond", base, 200},
		{"too many points", strings.Replace(base, `"history":[`, `"history":[`+strings.Repeat(`{},`, maxAppearanceComparisonPoints), 1), 422},
		{"ten fractional digits", strings.Replace(base, stamp, "2030-10-07T01:00:00.1234567881Z", 1), 422},
		{"invalid offset hour", strings.Replace(base, stamp, "2030-10-07T01:00:00.123456788-24:00", 1), 422},
		{"invalid offset minute", strings.Replace(base, stamp, "2030-10-07T01:00:00.123456788+01:60", 1), 422},
		{"unknown field", strings.Replace(base, `"kind":"activated"`, `"unknown":1,"kind":"activated"`, 1), 400},
		{"missing timezone", strings.Replace(base, stamp, strings.TrimSuffix(stamp, "Z"), 1), 400},
		{"past samples out of order", strings.Replace(base, stamp, "2030-10-07T01:00:00.123456789Z", 1), 422},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			server.ServeHTTP(w, localRequest(server, path, []byte(test.input)))
			if w.Code != test.code {
				t.Fatalf("got HTTP %d, want %d", w.Code, test.code)
			}
			if w.Code == 200 {
				var result appearanceComparisonResult
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				rule := comparisonRule(t, result, "clock")
				if result.EvaluatedAt.Format(time.RFC3339Nano) != "2030-10-07T01:00:00.123456789Z" || result.Applied != 3 || rule.State != "candidate" || !rule.ActiveAt.IsZero() {
					t.Fatalf("unexpected order or timestamp: %+v", result)
				}
			}
		})
	}
}
