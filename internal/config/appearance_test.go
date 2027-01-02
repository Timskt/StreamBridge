package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const appearanceTestAnchor = "2026-12-28T09:00:00+08:00"

func appearanceTestCalendar() *Schedule {
	return &Schedule{TimeZone: "Asia/Shanghai", Start: "09:00", End: "18:00", Days: []string{"mon"}}
}

func TestAppearanceValidationModesAndTiming(t *testing.T) {
	calendar := appearanceTestCalendar()
	condition := &AppearanceCondition{Key: "business:温度", Operator: "gt", Value: "40"}
	for _, tc := range []struct {
		name         string
		rule         AppearanceRule
		video, valid bool
	}{
		{"always", AppearanceRule{Mode: "always"}, false, true},
		{"always cannot persist scheduled history", AppearanceRule{Mode: "always", PersistHistory: true}, false, false},
		{"manual scheduled history", AppearanceRule{Mode: "manual", PersistHistory: true}, false, true},
		{"always loop", AppearanceRule{Mode: "always", Playback: "loop"}, true, true},
		{"always has duration", AppearanceRule{Mode: "always", DurationSeconds: 1}, true, false},
		{"always has calendar", AppearanceRule{Mode: "always", Calendar: calendar}, false, false},
		{"always once video", AppearanceRule{Mode: "always", Playback: "once"}, true, false},
		{"manual bounds", AppearanceRule{Mode: "manual", Calendar: calendar, CooldownMS: 600000, DebounceMS: 60000, DurationSeconds: 3600}, false, true},
		{"manual long duration", AppearanceRule{Mode: "manual", DurationSeconds: 3601}, false, false},
		{"manual negative duration", AppearanceRule{Mode: "manual", DurationSeconds: -1}, false, false},
		{"manual long cooldown", AppearanceRule{Mode: "manual", CooldownMS: 600001}, false, false},
		{"manual long debounce", AppearanceRule{Mode: "manual", DebounceMS: 60001}, false, false},
		{"manual extends", AppearanceRule{Mode: "manual", Repeat: "extend", DurationSeconds: 1}, false, true},
		{"manual extends without duration", AppearanceRule{Mode: "manual", Repeat: "extend"}, false, false},
		{"manual invalid repeat", AppearanceRule{Mode: "manual", Repeat: "skip"}, false, false},
		{"manual invalid playback", AppearanceRule{Mode: "manual", Playback: "rewind"}, true, false},
		{"manual with interval", AppearanceRule{Mode: "manual", IntervalSeconds: 30}, false, false},
		{"manual with absolute anchor", AppearanceRule{Mode: "manual", StartAt: appearanceTestAnchor}, false, false},
		{"once", AppearanceRule{Mode: "once", StartAt: appearanceTestAnchor, DurationSeconds: 1}, false, true},
		{"once stops at video end", AppearanceRule{Mode: "once", StartAt: appearanceTestAnchor, Playback: "once"}, true, true},
		{"once missing video", AppearanceRule{Mode: "once", StartAt: appearanceTestAnchor, Playback: "once"}, false, false},
		{"once loop missing duration", AppearanceRule{Mode: "once", StartAt: appearanceTestAnchor, Playback: "loop"}, true, false},
		{"once with calendar", AppearanceRule{Mode: "once", StartAt: appearanceTestAnchor, DurationSeconds: 1, Calendar: calendar}, false, false},
		{"once without anchor", AppearanceRule{Mode: "once", DurationSeconds: 1}, false, false},
		{"calendar", AppearanceRule{Mode: "calendar", Calendar: calendar}, false, true},
		{"calendar missing", AppearanceRule{Mode: "calendar"}, false, false},
		{"calendar invalid", AppearanceRule{Mode: "calendar", Calendar: &Schedule{TimeZone: "Local"}}, false, false},
		{"interval min anchored", AppearanceRule{Mode: "interval", StartAt: appearanceTestAnchor, IntervalSeconds: 1, DurationSeconds: 1}, false, true},
		{"interval max with calendar", AppearanceRule{Mode: "interval", Calendar: calendar, IntervalSeconds: 86400, DurationSeconds: 1}, false, true},
		{"interval too long", AppearanceRule{Mode: "interval", StartAt: appearanceTestAnchor, IntervalSeconds: 86401, DurationSeconds: 1}, false, false},
		{"interval no anchor", AppearanceRule{Mode: "interval", IntervalSeconds: 60, DurationSeconds: 1}, false, false},
		{"interval no duration", AppearanceRule{Mode: "interval", StartAt: appearanceTestAnchor, IntervalSeconds: 60}, true, false},
		{"random bounds", AppearanceRule{Mode: "random", Calendar: calendar, MinIntervalSeconds: 1, MaxIntervalSeconds: 86400, DurationSeconds: 1}, false, true},
		{"random inverted", AppearanceRule{Mode: "random", Calendar: calendar, MinIntervalSeconds: 31, MaxIntervalSeconds: 30, DurationSeconds: 1}, false, false},
		{"random too long", AppearanceRule{Mode: "random", Calendar: calendar, MinIntervalSeconds: 1, MaxIntervalSeconds: 86401, DurationSeconds: 1}, false, false},
		{"random no anchor", AppearanceRule{Mode: "random", MinIntervalSeconds: 1, MaxIntervalSeconds: 30, DurationSeconds: 1}, false, false},
		{"condition", AppearanceRule{Mode: "variable", Variable: condition, Calendar: calendar}, false, true},
		{"condition wrong mode", AppearanceRule{Mode: "manual", Variable: condition}, false, false},
		{"condition missing", AppearanceRule{Mode: "variable"}, false, false},
		{"event", AppearanceRule{Mode: "event", Event: strings.Repeat("a", 64), Calendar: calendar, DurationSeconds: 1}, false, true},
		{"event invalid name", AppearanceRule{Mode: "event", Event: strings.Repeat("a", 65), DurationSeconds: 1}, false, false},
		{"event wrong mode", AppearanceRule{Mode: "manual", Event: "alarm"}, false, false},
		{"event missing", AppearanceRule{Mode: "event", DurationSeconds: 1}, false, false},
		{"event no duration", AppearanceRule{Mode: "event", Event: "alarm"}, false, false},
		{"unknown mode", AppearanceRule{Mode: "other"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := tc.rule
			rule.ID = "stable_rule"
			if err := ValidateAppearance(rule, tc.video); (err == nil) != tc.valid {
				t.Fatalf("ValidateAppearance(%+v, %v) = %v, want valid=%v", rule, tc.video, err, tc.valid)
			}
		})
	}
}

func TestAppearanceValidationIDsAndAbsoluteAnchor(t *testing.T) {
	for _, tc := range []struct {
		id    string
		valid bool
	}{
		{"", false}, {".", false}, {"..", false}, {"中文", false}, {"a/b", false}, {"x-9_2.3", true},
		{strings.Repeat("a", 48), true}, {strings.Repeat("a", 49), false},
	} {
		if err := ValidateAppearance(AppearanceRule{ID: tc.id, Mode: "manual"}, false); (err == nil) != tc.valid {
			t.Errorf("ValidateAppearance(id=%q) = %v, want valid=%v", tc.id, err, tc.valid)
		}
	}
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{"1970-01-01T00:00:00Z", true}, {"1969-12-31T23:59:59Z", false},
		{"2026-12-28T09:00:00.123456789+05:30", true}, {"2026-12-28T09:00:00-00:30", true},
		{"2026-12-28T09:00:00+23:59", true}, {"2026-12-28T09:00:00+24:00", false},
		{"2026-12-28T09:00:00+00:60", false}, {"2026-12-28T09:00:00", false},
		{"2026-12-28T9:00:00+08:00", false}, {"2026-12-28T09:00:00,123Z", false},
		{"2026-12-28T09:00:00.1234567899Z", false}, {"2026-12-28t09:00:00z", false},
	} {
		if err := ValidateAppearance(AppearanceRule{ID: "timestamp", Mode: "once", StartAt: tc.value, DurationSeconds: 1}, false); (err == nil) != tc.valid {
			t.Errorf("ValidateAppearance(start_at=%q) = %v, want valid=%v", tc.value, err, tc.valid)
		}
	}
}

func TestAppearanceLiveDurationValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*AppearanceRule)
		video bool
		valid bool
	}{
		{"default once", func(r *AppearanceRule) {}, false, true},
		{"video once", func(r *AppearanceRule) { r.DurationSeconds, r.Playback = 0, "once" }, true, true},
		{"video loop with limit", func(r *AppearanceRule) { r.Playback = "loop" }, true, true},
		{"video loop without limit", func(r *AppearanceRule) { r.DurationSeconds, r.Playback = 0, "loop" }, true, false},
		{"text requires limit", func(r *AppearanceRule) { r.DurationSeconds = 0 }, false, false},
		{"playback requires video", func(r *AppearanceRule) { r.Playback = "once" }, false, false},
		{"minimum threshold", func(r *AppearanceRule) { r.LiveDuration.AfterSeconds = 1 }, false, true},
		{"maximum threshold", func(r *AppearanceRule) { r.LiveDuration.AfterSeconds = AppearanceLiveMaxSeconds }, false, true},
		{"zero threshold", func(r *AppearanceRule) { r.LiveDuration.AfterSeconds = 0 }, false, false},
		{"threshold outside range", func(r *AppearanceRule) { r.LiveDuration.AfterSeconds = AppearanceLiveMaxSeconds + 1 }, false, false},
		{"once has no interval", func(r *AppearanceRule) { r.LiveDuration.IntervalSeconds = 1 }, false, false},
		{"once has one run", func(r *AppearanceRule) { r.LiveDuration.MaxRuns = 1 }, false, true},
		{"once rejects two runs", func(r *AppearanceRule) { r.LiveDuration.MaxRuns = 2 }, false, false},
		{"interval without limit", func(r *AppearanceRule) { r.LiveDuration.Repeat, r.LiveDuration.IntervalSeconds = "interval", 1 }, false, true},
		{"after finish with limit", func(r *AppearanceRule) {
			r.LiveDuration.Repeat, r.LiveDuration.IntervalSeconds = "after_finish", AppearanceLiveMaxSeconds
			r.LiveDuration.Continuity, r.LiveDuration.MaxRuns = "continuous", AppearanceLiveMaxRuns
		}, false, true},
		{"repeat requires interval", func(r *AppearanceRule) { r.LiveDuration.Repeat = "interval" }, false, false},
		{"interval outside range", func(r *AppearanceRule) {
			r.LiveDuration.Repeat, r.LiveDuration.IntervalSeconds = "after_finish", AppearanceLiveMaxSeconds+1
		}, false, false},
		{"negative count", func(r *AppearanceRule) { r.LiveDuration.MaxRuns = -1 }, false, false},
		{"count outside range", func(r *AppearanceRule) {
			r.LiveDuration.Repeat, r.LiveDuration.IntervalSeconds, r.LiveDuration.MaxRuns = "interval", 5, AppearanceLiveMaxRuns+1
		}, false, false},
		{"unknown repeat", func(r *AppearanceRule) { r.LiveDuration.Repeat = "restart" }, false, false},
		{"unknown continuity", func(r *AppearanceRule) { r.LiveDuration.Continuity = "wall" }, false, false},
		{"restart as new", func(r *AppearanceRule) { r.LiveDuration.Restart = "reset" }, false, true},
		{"resume cumulative", func(r *AppearanceRule) { r.LiveDuration.Restart = "resume" }, false, true},
		{"unknown restart", func(r *AppearanceRule) { r.LiveDuration.Restart = "skip" }, false, false},
		{"no cross-process continuity", func(r *AppearanceRule) { r.LiveDuration.Restart, r.LiveDuration.Continuity = "resume", "continuous" }, false, false},
		{"mode requires clock", func(r *AppearanceRule) { r.LiveDuration = nil }, false, false},
		{"clock requires mode", func(r *AppearanceRule) { r.Mode = "manual" }, false, false},
		{"calendar", func(r *AppearanceRule) { r.Calendar = appearanceTestCalendar() }, false, false},
		{"calendar start", func(r *AppearanceRule) { r.StartAt = appearanceTestAnchor }, false, false},
		{"calendar interval", func(r *AppearanceRule) { r.IntervalSeconds = 30 }, false, false},
		{"retrigger", func(r *AppearanceRule) { r.Repeat = "ignore" }, false, false},
		{"cooldown", func(r *AppearanceRule) { r.CooldownMS = 100 }, false, false},
		{"debounce", func(r *AppearanceRule) { r.DebounceMS = 100 }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := AppearanceRule{ID: "insert", Mode: "live_duration", DurationSeconds: 10,
				LiveDuration: &AppearanceLiveDuration{AfterSeconds: 3600}}
			tc.edit(&rule)
			if err := ValidateAppearance(rule, tc.video); (err == nil) != tc.valid {
				t.Fatalf("invalid validation result: %v; want valid=%v", err, tc.valid)
			}
		})
	}
}

func TestAppearanceLiveDurationPlanPreservesAuthoredDefaults(t *testing.T) {
	rule := AppearanceRule{ID: "first", Mode: "live_duration", Playback: "once", LiveDuration: &AppearanceLiveDuration{
		AfterSeconds: 3600, Output: &AppearanceOutput{Protocol: "rtsp", ID: "/primary"},
	}}
	plan := appearanceTestPlan(t, rule)
	if !reflect.DeepEqual(plan.Rule, rule) {
		t.Fatal("save/reload without a rule edit would replace its current clock")
	}
	rule.LiveDuration.AfterSeconds = 7
	rule.LiveDuration.Output.ID = "/updated"
	if plan.Rule.LiveDuration.AfterSeconds != 3600 || plan.LiveDuration.ThresholdSeconds(0) != 3600 ||
		plan.LiveDuration.ThresholdSeconds(1) != 0 || plan.LiveDuration.Repeat != "once" || plan.LiveDuration.Continuity != "cumulative" {
		t.Fatalf("unexpected authored or compiled clock: %+v, %+v", plan.Rule.LiveDuration, plan.LiveDuration)
	}
	if plan.Rule.LiveDuration.Output.ID != "/primary" || plan.LiveDuration.Output.ID != "/primary" {
		t.Fatal("updating the authored output changed the plan")
	}
	plan.Rule.LiveDuration.Output.ID = "/draft"
	if plan.LiveDuration.Output.ID != "/primary" {
		t.Fatal("updating the saved output changed the compiled clock")
	}
	plan = appearanceTestPlan(t, AppearanceRule{ID: "repeat", Mode: "live_duration", DurationSeconds: 5,
		LiveDuration: &AppearanceLiveDuration{AfterSeconds: 3600, Repeat: "after_finish", IntervalSeconds: 7200, MaxRuns: 3}})
	for run, want := range []int{3600, 7200, 7200, 0, 0} {
		if got := plan.LiveDuration.ThresholdSeconds(run); got != want {
			t.Errorf("run %d threshold: got %d, want %d", run, got, want)
		}
	}
}

func TestAppearanceVariableMatchesBoundedScalarsExactly(t *testing.T) {
	for _, tc := range []struct {
		op, operand string
		match, miss []string
	}{
		{"exists", "", []string{"null", "false", "0", "[]", "{}", "\"\""}, []string{"", "  ", "{", string([]byte{34, 0xff, 34}), strings.Repeat(" ", 4096) + "0"}},
		{"eq", "", []string{"\"\""}, []string{"null", "false", "[]", "{}", "\"x\""}},
		{"eq", "你好", []string{"\"你好\"", " \"\\u4f60\\u597d\" "}, []string{"\"你好!\"", "[]"}},
		{"eq", "true", []string{"true", "\"true\""}, []string{"false", "null"}},
		{"eq", "1e1", []string{"1e1", "\"1e1\""}, []string{"10", "1E1"}},
		{"ne", "1", []string{"2", "true", "\"x\""}, []string{"1", "\"1\"", "null", "[]", "{}", ""}},
		{"gt", "9007199254740992", []string{"9007199254740993"}, []string{"9007199254740991", "9007199254740992", "\"9007199254740993\"", "1e100", "true"}},
		{"ge", "9007199254740993", []string{"9007199254740993", "900719925474099300e-2"}, []string{"9007199254740992"}},
		{"lt", "-0.001", []string{"-1.01e-3"}, []string{"-1.0e-3", "0", "null"}},
		{"le", "1e-99", []string{"1.0e-99", "0", "-1"}, []string{"2e-99", "1e-100", "true"}},
	} {
		plan := appearanceTestPlan(t, AppearanceRule{ID: "value", Mode: "variable", Variable: &AppearanceCondition{Key: "camera:status", Operator: tc.op, Value: tc.operand}})
		for _, value := range tc.match {
			if !plan.MatchesVariable([]byte(value)) {
				t.Errorf("operator %s %q did not match %q", tc.op, tc.operand, value)
			}
		}
		for _, value := range tc.miss {
			if plan.MatchesVariable([]byte(value)) {
				t.Errorf("operator %s %q unexpectedly matched %.64q", tc.op, tc.operand, value)
			}
		}
	}
	for _, condition := range []AppearanceCondition{
		{Key: "missing:key", Operator: "exists"}, {Key: "business:", Operator: "exists"},
		{Key: "business:bad\nname", Operator: "exists"}, {Key: "business:" + strings.Repeat("a", 129), Operator: "exists"},
		{Key: "business:key", Operator: "exists", Value: "false"}, {Key: "business:key", Operator: "eq", Value: strings.Repeat("a", 257)},
		{Key: "business:key", Operator: "eq", Value: "\x00"}, {Key: "business:key", Operator: "gt", Value: "NaN"},
		{Key: "business:key", Operator: "gt", Value: "1e999999999"}, {Key: "business:key", Operator: "gt", Value: "1/2"},
		{Key: "business:key", Operator: "bad", Value: "1"},
	} {
		if _, err := CompileAppearance(AppearanceRule{ID: "bad", Mode: "variable", Variable: &condition}); err == nil {
			t.Errorf("accepted invalid appearance condition %+v", condition)
		}
	}
}

func TestAppearanceCompiledPlanSnapshotsMutableFields(t *testing.T) {
	calendar := appearanceTestCalendar()
	calendar.IncludeDates = []string{"2026-12-29"}
	calendar.ExcludeDates = []string{"2027-01-04"}
	condition := &AppearanceCondition{Key: "business:温度", Operator: "gt", Value: "40"}
	plan := appearanceTestPlan(t, AppearanceRule{ID: "variable", Mode: "variable", Variable: condition, Calendar: calendar})
	calendar.Days[0], calendar.IncludeDates[0], calendar.ExcludeDates[0] = "sun", "2026-12-30", "2027-01-11"
	condition.Key, condition.Operator, condition.Value = "camera:online", "lt", "90"
	if plan.Rule.Calendar.Days[0] != "mon" || plan.Rule.Calendar.IncludeDates[0] != "2026-12-29" || plan.Rule.Calendar.ExcludeDates[0] != "2027-01-04" {
		t.Fatal("the compiled schedule references caller-owned slices")
	}
	if plan.Rule.Variable.Key != "business:温度" || !plan.MatchesVariable([]byte("50")) || plan.MatchesVariable([]byte("10")) {
		t.Fatal("the compiled condition references caller-owned fields")
	}
	at := appearanceTestTime(t, "2026-12-29T03:00:00Z")
	if !plan.Calendar.ActiveAt(at) || plan.Calendar.ActiveAt(at.AddDate(0, 0, 1)) {
		t.Fatal("the compiled matcher changed after editing the caller's calendar")
	}
}

func TestAppearanceYAMLAndJSONRoundTrip(t *testing.T) {
	const source = `id: sample
appearance:
  id: window
  mode: interval
  start_at: "2026-12-28T09:00:00.123456789+08:00"
  interval_seconds: 1800
  duration_seconds: 7
  repeat: restart
  calendar:
    time_zone: Asia/Shanghai
    start: "09:00"
    end: "18:00"
    days: [mon]
    exclude_dates: ["2027-01-04"]
layers:
  - type: text
    text: "温度"
    appearance:
      id: temp
      mode: variable
      variable: {key: "business:温度", operator: gt, value: "9007199254740992"}
  - type: text
    text: "计时提醒"
    appearance:
      id: timed
      mode: live_duration
      duration_seconds: 4
      live_duration: {after_seconds: 3600, repeat: after_finish, interval_seconds: 7200, continuity: continuous, max_runs: 2}
director_scenes:
  - id: notice
    audio: camera
    appearance: {id: evt, mode: event, event: "alarm", duration_seconds: 5}
    layers:
      - {type: text, text: "告警"}
`
	var filter Filter
	if err := yaml.Unmarshal([]byte(source), &filter); err != nil {
		t.Fatal(err)
	}
	if _, err := CompileFilter(filter); err != nil {
		t.Fatal(err)
	}
	for _, codec := range []struct {
		name      string
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		{"yaml", yaml.Marshal, yaml.Unmarshal}, {"json", json.Marshal, json.Unmarshal},
	} {
		t.Run(codec.name, func(t *testing.T) {
			data, err := codec.marshal(filter)
			if err != nil {
				t.Fatal(err)
			}
			var got Filter
			if err := codec.unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, filter) {
				t.Fatalf("appearance template round-trip changed its rules: %v", err)
			}
			plan := appearanceTestPlan(t, *got.Appearance)
			point := appearanceTestTime(t, appearanceTestAnchor).Add(123456789 * time.Nanosecond)
			if next := plan.Next(point.Add(-time.Nanosecond)); !next.Equal(point) {
				t.Fatalf("decoded appearance had next point %s, want %s", next, point)
			}
		})
	}
}

func TestAppearanceTemplateScopesAndPlaybackController(t *testing.T) {
	once := &AppearanceRule{ID: "insert", Mode: "manual", Playback: "once"}
	justText := FilterLayer{Type: "text", Text: "Notice"}
	insert := FilterLayer{Type: "video", FullFrame: true, File: "clip.mp4"}
	calendar := appearanceTestCalendar()
	check := func(t *testing.T, f Filter, want string) {
		t.Helper()
		_, err := CompileFilter(f)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("CompileFilter = %v, want %q", err, want)
		}
	}
	t.Run("template sees permanent and scheduled video", func(t *testing.T) {
		filter := Filter{ID: "view", Appearance: once, Layers: []FilterLayer{insert}}
		check(t, filter, "")
		filter.Layers[0] = justText
		filter.Scenes = []FilterScene{{Schedule: *calendar, Layers: []FilterLayer{insert}}}
		check(t, filter, "")
		filter.Scenes[0].Layers[0].Disabled = true
		check(t, filter, "playback requires a video layer")
	})
	t.Run("director playback is separate", func(t *testing.T) {
		filter := Filter{ID: "view", Appearance: once, Layers: []FilterLayer{justText}, DirectorScenes: []DirectorScene{{ID: "clip", Audio: "asset", Layers: []FilterLayer{insert}}}}
		check(t, filter, "playback requires a video layer")
		filter.Appearance = nil
		filter.DirectorScenes[0].Appearance = once
		check(t, filter, "")
		filter.DirectorScenes[0].Audio = "camera"
		filter.DirectorScenes[0].Layers[0] = justText
		check(t, filter, "playback requires a video layer")
	})
	t.Run("second playback controller and duplicate rule", func(t *testing.T) {
		other := *once
		other.ID = "other"
		filter := Filter{ID: "view", Appearance: once, Layers: []FilterLayer{insert}}
		filter.Layers[0].Appearance = &other
		check(t, filter, "single appearance rule")
		other.ID, other.Playback = once.ID, ""
		filter.Layers[0].Appearance = nil
		filter.Scenes = []FilterScene{{Schedule: *calendar, Layers: []FilterLayer{justText}}}
		filter.Scenes[0].Layers[0].Appearance = &other
		check(t, filter, "duplicate appearance id")
		filter.Scenes[0].Layers[0].Disabled = true
		check(t, filter, "duplicate appearance id")
	})
	t.Run("filter and scene fit command identifiers", func(t *testing.T) {
		filter := Filter{ID: strings.Repeat("a", 128), Layers: []FilterLayer{justText},
			DirectorScenes: []DirectorScene{{ID: strings.Repeat("b", 64), Audio: "camera", Layers: []FilterLayer{insert}, Appearance: once}}}
		check(t, filter, "")
		filter.DirectorScenes[0].ID += "b"
		check(t, filter, "1-64 bytes")
		filter.DirectorScenes[0].ID = "clip"
		filter.ID += "a"
		check(t, filter, "1-128 bytes")
	})
}

func TestAppearanceTemplateVariablesIgnoreDisabledLayers(t *testing.T) {
	rule := func(id, key string) *AppearanceRule {
		return &AppearanceRule{ID: id, Mode: "variable", Variable: &AppearanceCondition{Key: key, Operator: "exists"}}
	}
	layer := func(id, key string, disabled bool) FilterLayer {
		return FilterLayer{Type: "text", Text: "Notice", Appearance: rule(id, key), Disabled: disabled}
	}
	filter := Filter{ID: "main", Appearance: rule("template", "business:plan"),
		Layers: []FilterLayer{layer("permanent", "camera:enabled", false), layer("off", "web:off", true)},
		Scenes: []FilterScene{{Schedule: *appearanceTestCalendar(), Layers: []FilterLayer{layer("scheduled", "business:plan", false)}}},
		DirectorScenes: []DirectorScene{{ID: "clip", Audio: "camera", Appearance: rule("scene", "web:scene"),
			Layers: []FilterLayer{layer("scene-layer", "camera:selected", false), layer("scene-off", "web:off", true)}}},
	}
	if _, err := CompileFilter(filter); err != nil {
		t.Fatal(err)
	}
	ids := filter.AppearanceByID()
	if len(ids) != 5 {
		t.Fatalf("appearance plan found %d active rules, want 5", len(ids))
	}
	for _, id := range []string{"template", "permanent", "scheduled", "scene", "scene-layer"} {
		if ids[id] == nil {
			t.Fatalf("appearance plan is missing rule %q", id)
		}
	}
	keys := (&Config{Filters: []Filter{filter}}).AppearanceVariableKeys()
	want := map[string]struct{}{"business:plan": {}, "camera:enabled": {}, "web:scene": {}, "camera:selected": {}}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("variable dependencies = %v, want %v", keys, want)
	}
}

func TestAppearanceCannotSuppressPrivacyOrGeometry(t *testing.T) {
	rule := &AppearanceRule{ID: "optional", Mode: "manual"}
	for _, layer := range []FilterLayer{
		{Type: "mask", FullFrame: true}, {Type: "mosaic", Width: 24, Height: 24},
		{Type: "blur", Width: 24, Height: 24}, {Type: "crop", Width: 24, Height: 24},
		{Type: "resize", Width: 24, Height: 24}, {Type: "rotate", Angle: 90}, {Type: "hflip"}, {Type: "vflip"},
	} {
		for _, disabled := range []bool{false, true} {
			layer.Appearance, layer.Disabled = rule, disabled
			f := Filter{ID: "view", Layers: []FilterLayer{layer}}
			if _, err := CompileFilter(f); err == nil || !strings.Contains(err.Error(), "geometry and privacy") {
				t.Errorf("accepted appearance on %s (disabled=%v): %v", layer.Type, disabled, err)
			}
		}
	}
	mask := FilterLayer{Type: "mask", FullFrame: true}
	video := FilterLayer{Type: "video", FullFrame: true, File: "insert.mp4", Appearance: rule}
	f := Filter{ID: "view", Layers: []FilterLayer{mask, video}}
	if _, err := CompileFilter(f); err == nil || !strings.Contains(err.Error(), "cannot follow a privacy mask") {
		t.Fatalf("accepted a conditional full-frame video following a privacy mask: %v", err)
	}
	f.Layers[0], f.Layers[1] = video, mask
	if _, err := CompileFilter(f); err != nil {
		t.Fatalf("rejected a conditional full-frame video followed by a privacy mask: %v", err)
	}
}
