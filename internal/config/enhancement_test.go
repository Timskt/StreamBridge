package config

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEnhancementConfigRoundTripAndAssetProtection(t *testing.T) {
	spec := Filter{ID: "lobby", Enhancement: &Enhancement{
		Mode: "auto", Strength: new(0), Denoise: 20, Detail: 10, Deblock: true,
		ReferenceFile: "view.jpg", Baseline: true, PersistBaseline: true, AlertBelow: 60, AutoColor: true,
		Zones:       []EnhancementZone{{X: 50, Width: 50, Height: 80, Strength: 90, Feather: 30, Action: "shadows"}},
		Environment: &EnhancementEnvironment{Variable: "business:lux", Kind: "lux"},
	}}
	if err := ValidateFilter(spec); err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var parsed Filter
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(parsed)
	if err != nil {
		t.Fatal(err)
	}
	var api Filter
	if err := json.Unmarshal(data, &api); err != nil || !reflect.DeepEqual(spec.Enhancement, api.Enhancement) {
		t.Fatalf("YAML and API mismatch: %v %+v", err, api.Enhancement)
	}
	cfg := Config{Filters: []Filter{api}}
	if !cfg.ReferencesAsset("VIEW.jpg") || cfg.ReferencesAsset("other.jpg") {
		t.Fatal("reference asset was not protected")
	}
}

func TestEnhancementValidation(t *testing.T) {
	for _, edit := range []func(*Enhancement){
		func(e *Enhancement) { e.Mode = "auto-enable" },
		func(e *Enhancement) { e.Gamma = math.NaN() },
		func(e *Enhancement) { e.Dehaze = 101 },
		func(e *Enhancement) { e.Strength = new(-1) },
		func(e *Enhancement) { e.SampleSeconds = 61 },
		func(e *Enhancement) { e.PersistBaseline = true },
		func(e *Enhancement) { e.Environment = &EnhancementEnvironment{Kind: "weather", Variable: "no-space"} },
		func(e *Enhancement) {
			e.Environment = &EnhancementEnvironment{Kind: "custom", Variable: "business:lux"}
		},
		func(e *Enhancement) { e.ReferenceFile = "../view.jpg" },
		func(e *Enhancement) { e.ReferenceFile = "http://invalid/view.jpg" },
		func(e *Enhancement) { e.ReferenceFile = "clip.mp4" },
		func(e *Enhancement) { e.ReferenceFile, e.Reference = "view.jpg", 1 },
		func(e *Enhancement) { e.Model = "remote" },
		func(e *Enhancement) { e.Mode, e.Locked = "manual", true },
		func(e *Enhancement) { e.Regions = []MeteringRegion{{Width: 100, Height: 100, Exclude: true}} },
		func(e *Enhancement) { e.Regions = []MeteringRegion{{Width: 0.2, Height: 100}} },
		func(e *Enhancement) {
			e.Zones = []EnhancementZone{{Width: 40, Height: 40, Action: "other", Strength: 15}}
		},
		func(e *Enhancement) {
			e.Zones = []EnhancementZone{{Width: 40, Height: 40, Action: "original", Strength: 15, Feather: 51}}
		},
		func(e *Enhancement) {
			z := EnhancementZone{Width: 80, Height: 80, Action: "original", Strength: 80}
			e.Zones = []EnhancementZone{z, z}
		},
	} {
		e := &Enhancement{Mode: "auto"}
		edit(e)
		if err := ValidateFilter(Filter{ID: "test", Enhancement: e}); err == nil {
			t.Fatalf("accepted %+v", e)
		}
	}
	for _, e := range []*Enhancement{{Mode: "auto", Stabilize: true}, {Mode: "manual", Model: "sr2x"}} {
		for _, kind := range []string{"mask", "blur", "mosaic"} {
			mask := FilterLayer{Type: kind, Width: 32, Height: 32}
			if err := ValidateFilter(Filter{ID: "test", Enhancement: e, Layers: []FilterLayer{mask}}); err == nil {
				t.Fatalf("%s must reject geometry change", kind)
			}
		}
	}
}

func TestEnhancementEnvironmentBindings(t *testing.T) {
	lux := EnhancementEnvironment{Kind: "lux", Variable: "camera:lux"}
	daylight := EnhancementEnvironment{Kind: "daylight", Variable: "business:day"}
	weather := EnhancementEnvironment{Kind: "weather", Variable: "business:weather"}
	e := &Enhancement{Mode: "auto", Environments: []EnhancementEnvironment{lux, daylight, weather}}
	if err := ValidateFilter(Filter{ID: "meter", Enhancement: e}); err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var parsed, api Enhancement
	if err = yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(parsed)
	if err != nil || json.Unmarshal(data, &api) != nil || !reflect.DeepEqual(*e, api) {
		t.Fatal("combined environment lost on YAML/API round trip")
	}
	cfg := Config{Filters: []Filter{{ID: "main", Enhancement: e}, {ID: "detail", Enhancement: &Enhancement{Mode: "manual", Environment: &lux}}, {ID: "other"}}}
	keys := cfg.AppearanceVariableKeys()
	if len(keys) != 3 {
		t.Fatalf("variable count %d", len(keys))
	}
	for _, key := range []string{lux.Variable, daylight.Variable, weather.Variable} {
		if _, ok := keys[key]; !ok {
			t.Fatal("binding lost:", key)
		}
	}
	for _, invalid := range []Enhancement{
		{Environment: &lux, Environments: []EnhancementEnvironment{weather}},
		{Environments: []EnhancementEnvironment{weather, {Kind: "weather", Variable: "camera:station"}}},
		{Environments: []EnhancementEnvironment{lux, {Kind: "weather", Variable: lux.Variable}}},
		{Environments: []EnhancementEnvironment{daylight, {Kind: "unknown", Variable: "business:station"}}},
		{Environments: []EnhancementEnvironment{daylight, {Kind: "weather", Variable: "outside"}}},
		{Environments: []EnhancementEnvironment{lux, daylight, weather, {}}},
	} {
		invalid.Mode = "auto"
		if err := ValidateFilter(Filter{ID: "meter", Enhancement: &invalid}); err == nil {
			t.Fatalf("invalid environment accepted: %+v", invalid)
		}
	}
}
