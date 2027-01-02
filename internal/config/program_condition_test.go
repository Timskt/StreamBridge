package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestProgramConditionReferencesAndRestrictions(t *testing.T) {
	const input = `
playlist:
  - file: red.png
    duration_ms: 500
    rate_limit: {starts: 2, window_seconds: 600}
    condition:
      all:
        - {key: 'business:ready', operator: eq, value: 'true'}
        - not: {key: 'camera:heat', operator: gt, value: '28.7'}
  - source: entrance
    duration_ms: 2000
    condition: {key: 'business:ready', operator: exists}
  - file: video.mp4
    disabled: true
    condition: {key: 'web:unused', operator: exists}
`
	var raw VirtualSource
	if err := yaml.Unmarshal([]byte(input), &raw); err != nil {
		t.Fatal(err)
	}
	spec := raw.WithDefaults()
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	raw.Playlist[0].Condition.All[1].Not.Value = "99"
	if spec.Playlist[0].Condition.All[1].Not.Value != "28.7" || !spec.Playlist[1].Restricted() {
		t.Fatal("condition was not copied or did not restrict the program")
	}
	for _, codec := range []struct {
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{{yaml.Marshal, yaml.Unmarshal}, {json.Marshal, json.Unmarshal}} {
		data, err := codec.marshal(spec)
		var restored VirtualSource
		if err != nil || codec.unmarshal(data, &restored) != nil || !reflect.DeepEqual(spec, restored) {
			t.Fatal("condition did not round trip")
		}
	}
	cfg := Config{Sources: []Source{{ID: "test", VirtualSource: &spec}}}
	want := map[string]struct{}{"business:ready": {}, "camera:heat": {}}
	if got := cfg.AppearanceVariableKeys(); !reflect.DeepEqual(got, want) {
		t.Fatalf("variable subscriptions: %v, want %v", got, want)
	}
	cfg.Sources[0].Disabled = true
	if len(cfg.AppearanceVariableKeys()) != 0 {
		t.Fatal("subscribed a disabled program")
	}
	still, camera := spec.Playlist[0], spec.Playlist[1]
	still.RateLimit = nil
	for _, invalid := range []VirtualSource{
		{Playlist: []VirtualItem{still}, Clock: "viewer"},
		{Playlist: []VirtualItem{still}, EndAction: "image", EndFile: "rED.png"},
		{Playlist: []VirtualItem{still}, BackupFile: "red.png"},
		{Playlist: []VirtualItem{still, {File: "RED.png", DurationMS: 500}}},
		{Playlist: []VirtualItem{camera, {Source: "entrance", DurationMS: 2000}}},
		{Playlist: []VirtualItem{camera}, EndAction: "source", EndSource: "entrance"},
		{Playlist: []VirtualItem{{File: "f.mp4", Condition: &AppearanceCondition{Key: "unsupported:x", Operator: "exists"}}}},
	} {
		if err := invalid.Validate(); err == nil {
			t.Errorf("accepted invalid condition: %+v", invalid)
		}
	}
}

func TestProgramConditionLeaseComposition(t *testing.T) {
	now := time.Now()
	short, long := now.Add(time.Minute), now.Add(time.Hour)
	a := AppearanceCondition{Key: "business:flag", Operator: "eq", Value: "true"}
	b := AppearanceCondition{Key: "camera:heat", Operator: "gt", Value: "30"}
	neg := func(item AppearanceCondition) AppearanceCondition { return AppearanceCondition{Not: &item} }
	for _, test := range []struct {
		condition  AppearanceCondition
		flag, heat string
		want       time.Time
	}{
		{AppearanceCondition{All: []AppearanceCondition{a, b}}, "true", "31", short},
		{AppearanceCondition{Any: []AppearanceCondition{a, b}}, "true", "31", long},
		{AppearanceCondition{Any: []AppearanceCondition{a, b}}, "true", "", short},
		{AppearanceCondition{Any: []AppearanceCondition{a, b}}, "", "31", long},
		{neg(AppearanceCondition{Any: []AppearanceCondition{a, b}}), "false", "28", short},
		{neg(AppearanceCondition{All: []AppearanceCondition{a, b}}), "false", "28", long},
		{neg(AppearanceCondition{All: []AppearanceCondition{a, b}}), "true", "28", long},
		{neg(AppearanceCondition{All: []AppearanceCondition{a, b}}), "", "28", long},
		{neg(AppearanceCondition{All: []AppearanceCondition{a, b}}), "", "31", time.Time{}},
		{neg(AppearanceCondition{Any: []AppearanceCondition{a, b}}), "invalid", "28", time.Time{}},
		{AppearanceCondition{All: []AppearanceCondition{neg(a), neg(b)}}, "false", "null", time.Time{}},
	} {
		plan, err := test.condition.Compile()
		if err != nil || !slices.Equal(plan.VariableKeys(), []string{a.Key, b.Key}) {
			t.Fatalf("compile variables: %v", err)
		}
		lookup := func(k string) ([]byte, time.Time) {
			if k == a.Key {
				return []byte(test.flag), short
			}
			return []byte(test.heat), long
		}
		if got := plan.MatchUntil(now, lookup); !got.Equal(test.want) {
			t.Errorf("%+v (%q, %q): lease %v, want %v", test.condition, test.flag, test.heat, got, test.want)
		}
		if plan.MatchesVariables(func(k string) []byte { raw, _ := lookup(k); return raw }) != !test.want.IsZero() {
			t.Fatal("variable matching and lease disagree")
		}
		if !test.want.IsZero() && !plan.MatchUntil(test.want, lookup).IsZero() {
			t.Error("lease still active at exclusive boundary")
		}
	}
}
