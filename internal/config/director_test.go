package config

import (
	"encoding/json"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDirectorScenesDecodeAndRoundTrip(t *testing.T) {
	const document = "id: main\nlayers:\n  - {type: mask, width: 16, height: 16}\ndirector_scenes:\n  - id: alert\n    name: 门口告警\n    priority: 70\n    cooldown_ms: 1000\n    debounce_ms: 200\n    audio: mute\n    layers:\n      - {type: text, text: 请核实, x: 16, y: 16}\n"
	var filter Filter
	if err := yaml.Unmarshal([]byte(document), &filter); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFilter(filter); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(filter)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip Filter
	if err := json.Unmarshal(data, &roundtrip); err != nil || !reflect.DeepEqual(filter, roundtrip) {
		t.Fatalf("director scenes changed in JSON round trip: %v", err)
	}
	if len(filter.AllLayers()) != 2 || filter.DirectorScenes[0].ID != "alert" {
		t.Fatal("director layers were not included in bounded asset inspection")
	}
}

func TestDirectorScenesEnforceSafeLibraryLimits(t *testing.T) {
	base := Filter{ID: "main", Layers: []FilterLayer{{Type: "clock"}}}
	invalid := []DirectorScene{
		{ID: "", Layers: []FilterLayer{{Type: "clock"}}},
		{ID: "../outside", Layers: []FilterLayer{{Type: "clock"}}},
		{ID: "duplicate", Audio: "mix", Layers: []FilterLayer{{Type: "clock"}}},
		{ID: "empty"},
		{ID: "bad-layer", Layers: []FilterLayer{{Type: "image", File: "../outside.png"}}},
		{ID: "priority", Priority: 1001, Layers: []FilterLayer{{Type: "clock"}}},
		{ID: "debounce", DebounceMS: 60001, Layers: []FilterLayer{{Type: "clock"}}},
	}
	for _, scene := range invalid {
		if scene.Audio == "" {
			scene.Audio = "camera"
		}
		candidate := base
		candidate.DirectorScenes = []DirectorScene{scene}
		if err := ValidateFilter(candidate); err == nil {
			t.Errorf("accepted invalid director scene %+v", scene)
		}
	}
	candidate := base
	candidate.DirectorScenes = []DirectorScene{{ID: "same", Audio: "camera", Layers: []FilterLayer{{Type: "clock"}}}, {ID: "same", Audio: "camera", Layers: []FilterLayer{{Type: "clock"}}}}
	if err := ValidateFilter(candidate); err == nil {
		t.Fatal("accepted duplicate director scene ID")
	}
	candidate.DirectorScenes = []DirectorScene{{ID: "alert", Audio: "camera", TriggerAlerts: []string{"registration_retry", "output_stalled"}, Layers: []FilterLayer{{Type: "clock"}}}}
	if err := ValidateFilter(candidate); err != nil {
		t.Fatalf("rejected valid alert triggers: %v", err)
	}
	candidate.DirectorScenes[0].TriggerAlerts = []string{"unknown_reason"}
	if err := ValidateFilter(candidate); err == nil {
		t.Fatal("accepted an unknown operational alert trigger")
	}
	candidate.DirectorScenes[0].TriggerAlerts = []string{"input_stalled", "input_stalled"}
	if err := ValidateFilter(candidate); err == nil {
		t.Fatal("accepted a duplicate operational alert trigger")
	}
	candidate.DirectorScenes = []DirectorScene{{ID: "too-many-layers", Audio: "camera", Layers: []FilterLayer{{Type: "clock"}, {Type: "clock"}}}}
	candidate.Layers = make([]FilterLayer, 31)
	for i := range candidate.Layers {
		candidate.Layers[i] = FilterLayer{Type: "clock"}
	}
	if err := ValidateFilter(candidate); err == nil {
		t.Fatal("accepted more than 32 total layers")
	}
}
