package editor

import (
	"slices"
	"testing"
	"time"

	"streambridge/internal/config"
)

func compareAt(t *testing.T, sample appearanceComparison, at time.Time) appearanceComparisonResult {
	t.Helper()
	sample.At = at
	result, err := sample.compare()
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func comparisonRule(t *testing.T, result appearanceComparisonResult, id string) comparedAppearance {
	t.Helper()
	for _, rule := range result.Rules {
		if rule.ID == id {
			return rule
		}
	}
	t.Fatalf("missing rule %s", id)
	return comparedAppearance{}
}

func TestAppearanceComparisonFaultRecovery(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 123456789, time.UTC)
	at := func(offset int) time.Time { return start.Add(time.Duration(offset) * time.Millisecond) }
	sample := appearanceComparison{Filter: config.Filter{ID: "comparison", Layers: []config.FilterLayer{
		{Type: "text", Text: "live", Appearance: &config.AppearanceRule{ID: "base", Mode: "always"}},
	}, DirectorScenes: []config.DirectorScene{
		{ID: "programme", Priority: 1, Audio: "camera", Appearance: &config.AppearanceRule{ID: "show", Mode: "manual", DurationSeconds: 15, CooldownMS: 20000}, Layers: []config.FilterLayer{{Type: "clock"}}},
		{ID: "fault", Priority: 10, Audio: "mute", TriggerAlerts: []string{"input_stalled", "output_stalled"}, DebounceMS: 500, CooldownMS: 5000, Layers: []config.FilterLayer{{Type: "image", File: "offline.png", FullFrame: true}}},
	}}, History: []appearanceComparisonPoint{
		{At: at(0), Kind: "activated", Rule: "show"},
		{At: at(1000), Kind: "fault_on", Fault: "input_stalled"},
		{At: at(1200), Kind: "fault_on", Fault: "output_stalled"},
		{At: at(1600), Kind: "fault_off", Fault: "input_stalled"},
		{At: at(2000), Kind: "fault_off", Fault: "output_stalled"},
		{At: at(3000), Kind: "fault_on", Fault: "input_stalled"},
		{At: at(7200), Kind: "fault_off", Fault: "input_stalled"},
	}}
	for _, test := range []struct {
		offset, applied                    int
		winner, restore, sceneState, fault string
		next                               int
	}{
		{-1, 0, "", "", "waiting", "", 0},
		{0, 1, "programme", "", "waiting", "", 0},
		{1000, 2, "programme", "", "fault_debounce", "input_stalled", 1500},
		{1499, 3, "programme", "", "fault_debounce", "input_stalled", 1500},
		{1500, 3, "fault", "programme", "selected", "input_stalled", 0},
		{1600, 4, "fault", "programme", "selected", "output_stalled", 0},
		{2000, 5, "programme", "", "waiting", "", 0},
		{3000, 6, "programme", "", "fault_cooldown", "input_stalled", 6500},
		{6500, 6, "programme", "", "fault_debounce", "input_stalled", 7000},
		{7000, 6, "fault", "programme", "selected", "input_stalled", 0},
		{7200, 7, "programme", "", "waiting", "", 0},
		{15000, 7, "", "", "waiting", "", 0},
	} {
		result := compareAt(t, sample, at(test.offset))
		scene := result.Scenes[1]
		if result.Applied != test.applied || result.Winner != test.winner || result.Restore != test.restore || scene.State != test.sceneState || scene.Fault != test.fault || test.next != 0 && !scene.ReadyAt.Equal(at(test.next)) {
			t.Fatalf("at %d ms: %+v", test.offset, result)
		}
		base := comparisonRule(t, result, "base")
		if test.winner == "fault" && (base.State != "covered_by_full_frame" || base.BlockedBy != "fault") || test.winner != "fault" && base.State != "candidate" {
			t.Fatalf("at %d ms: %+v", test.offset, base)
		}
	}
	sample.ManualRules = []string{"show"}
	if rule := comparisonRule(t, compareAt(t, sample, at(16000)), "show"); rule.State != "cooldown" || !rule.Cooldown.Equal(at(20000)) || !rule.Until.IsZero() {
		t.Fatalf("expected cooldown, got %+v", rule)
	}
	if rule := comparisonRule(t, compareAt(t, sample, at(20000)), "show"); rule.State != "candidate" || rule.Reason != "" || !rule.Until.IsZero() || !rule.Cooldown.IsZero() {
		t.Fatalf("missed cooldown boundary: %+v", rule)
	}
}

func TestAppearanceComparisonRepeatWhileActive(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	seconds := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	rule := config.AppearanceRule{ID: "notice", Mode: "event", Event: "notify", CooldownMS: 5000, DurationSeconds: 10}
	sample := appearanceComparison{Filter: config.Filter{ID: "demo", Layers: []config.FilterLayer{{Type: "text", Text: "demo", Appearance: &rule}}},
		Events: []string{"notify"}, History: []appearanceComparisonPoint{{At: start, Kind: "activated", Rule: "notice"}}}

	for _, test := range []struct {
		repeat, reason   string
		at, since, until int
		cooldown         time.Time
	}{
		{"ignore", "sampled_activation", 2, 0, 10, seconds(5)},
		{"extend", "extended", 2, 0, 12, seconds(5)},
		{"restart", "cooldown", 2, 0, 10, seconds(5)},
		{"restart", "sampled_restart", 5, 5, 15, seconds(10)},
	} {
		rule.Repeat = test.repeat
		got := comparisonRule(t, compareAt(t, sample, seconds(test.at)), rule.ID)
		if got.State != "candidate" || got.Reason != test.reason || !got.ActiveAt.Equal(seconds(test.since)) || !got.Until.Equal(seconds(test.until)) || !got.Cooldown.Equal(test.cooldown) {
			t.Errorf("%s at %d: %+v", test.repeat, test.at, got)
		}
	}
}

func TestAppearanceComparisonActivationAndSuppression(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	next := start.Add(time.Nanosecond)
	sample := appearanceComparison{Filter: config.Filter{ID: "demo", Layers: []config.FilterLayer{
		{Type: "video", FullFrame: true, File: "clip.mp4", Appearance: &config.AppearanceRule{ID: "clip", Mode: "event", Event: "show", Playback: "once"}},
		{Type: "clock", Appearance: &config.AppearanceRule{ID: "after", Mode: "after_playback", AfterRule: "clip", DurationSeconds: 2}},
	}}}
	for _, reason := range []string{"playback_ended", "startup_timeout", "cancelled", "duration_elapsed"} {
		sample.History = []appearanceComparisonPoint{{At: start, Kind: "activated", Rule: "clip"}, {At: next, Kind: "end", Rule: "clip", Reason: reason}}
		result := compareAt(t, sample, next)
		if before := comparisonRule(t, compareAt(t, sample, start), "clip"); !before.ActiveAt.Equal(start) || before.State != "candidate" {
			t.Fatalf("missing explicit activation: %+v", before)
		}
		if (comparisonRule(t, result, "after").State == "candidate") != (reason == "playback_ended") || comparisonRule(t, result, "clip").State == "candidate" {
			t.Fatalf("incorrect %s edge: %+v", reason, result)
		}
		if comparisonRule(t, compareAt(t, sample, next.Add(time.Nanosecond)), "after").Matched {
			t.Fatal("EOF became a persistent signal")
		}
	}
	check := func(want string, kinds ...string) {
		t.Helper()
		sample.History = nil
		for _, kind := range kinds {
			sample.History = append(sample.History, appearanceComparisonPoint{At: start, Kind: kind, Rule: "clip"})
		}
		got := comparisonRule(t, compareAt(t, sample, start), "clip")
		if got.State != want {
			t.Errorf("points %v returned %+v, want %s", kinds, got, want)
		}
	}
	check("paused", "activated", "paused")
	check("waiting", "paused", "signal", "resumed")
	check("candidate", "paused", "resumed", "signal")
	check("skipped", "skip_armed", "signal")
	check("candidate", "skip_armed", "skip_cleared", "signal")
	check("candidate", "signal")
	if after := comparisonRule(t, compareAt(t, sample, next), "clip"); after.State != "waiting" {
		t.Fatalf("trigger attempt was treated as a confirmed activation: %+v", after)
	}
}

func TestAppearanceComparisonHistoryBounds(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	point := appearanceComparisonPoint{At: start, Kind: "activated", Rule: "manual"}
	sample := appearanceComparison{At: start, Filter: config.Filter{ID: "demo", Layers: []config.FilterLayer{{Type: "text", Text: "demo", Appearance: &config.AppearanceRule{ID: "manual", Mode: "manual"}}}}}
	sample.History = slices.Repeat([]appearanceComparisonPoint{point}, maxAppearanceComparisonPoints)
	if _, err := sample.compare(); err != nil {
		t.Fatal(err)
	}
	for _, history := range [][]appearanceComparisonPoint{
		append(sample.History, point),
		{{At: start.Add(time.Second), Kind: "signal", Rule: "manual"}, point},
		{{At: start, Kind: "activated", Rule: "unknown"}},
		{{At: start, Kind: "fault_on", Fault: "output_stalled"}},
		{{At: start, Kind: "skip_armed", Rule: "manual"}},
		{{At: start, Kind: "activated", Rule: "manual", Fault: "output_stalled"}},
		{{At: start, Kind: "end", Rule: "manual", Reason: "playback_ended"}},
		{{At: start, Kind: "end", Rule: "manual", Reason: "arbitrary"}},
		{{At: start, Kind: "trigger", Rule: "manual"}},
		{{At: start.Add(time.Second), Kind: "imaginary", Rule: "manual"}},
		{{Kind: "activated", Rule: "manual"}},
	} {
		sample.History = history
		if _, err := sample.compare(); err == nil {
			t.Errorf("invalid history accepted: %+v", history)
		}
	}
}
