package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDirectorScenesDecodeAndRoundTrip(t *testing.T) {
	const document = "id: main\nlayers:\n  - {type: mask, width: 16, height: 16}\ndirector_scenes:\n  - id: alert\n    name: 门口告警\n    priority: 70\n    cooldown_ms: 1000\n    debounce_ms: 200\n    audio: mute\n    trigger_schedule: {time_zone: Asia/Shanghai, start: '22:00', end: '02:00', days: [mon, fri]}\n    layers:\n      - {type: text, text: 请核实, x: 16, y: 16}\n"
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
	if schedule := filter.DirectorScenes[0].TriggerSchedule; schedule == nil || schedule.TimeZone != "Asia/Shanghai" || schedule.Start != "22:00" || !reflect.DeepEqual(schedule.Days, []string{"mon", "fri"}) {
		t.Fatalf("director trigger schedule changed during decoding: %+v", schedule)
	}
}

func TestDirectorSceneTriggerScheduleValidation(t *testing.T) {
	valid := Schedule{TimeZone: "Asia/Shanghai", Start: "22:00", End: "02:00", Days: []string{"mon", "fri"}}
	filter := Filter{ID: "main", DirectorScenes: []DirectorScene{{ID: "scheduled", Audio: "camera", TriggerSchedule: &valid, Layers: []FilterLayer{{Type: "clock"}}}}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("valid cross-midnight scene schedule was rejected: %v", err)
	}
	invalid := []Schedule{
		{TimeZone: "Local", Start: "22:00", End: "02:00", Days: []string{"mon"}},
		{TimeZone: "UTC", Start: "22:00", End: "22:00", Days: []string{"mon"}},
		{TimeZone: "UTC", Start: "25:00", End: "02:00", Days: []string{"mon"}},
		{TimeZone: "UTC", Start: "22:00", End: "02:00"},
		{TimeZone: "UTC", Start: "22:00", End: "02:00", Days: []string{"mon", "mon"}},
	}
	for _, schedule := range invalid {
		filter.DirectorScenes[0].TriggerSchedule = &schedule
		if err := ValidateFilter(filter); err == nil || !strings.Contains(err.Error(), "trigger schedule") {
			t.Errorf("invalid director schedule did not return contextual validation error: %+v, %v", schedule, err)
		}
	}
	filter.DirectorScenes[0].TriggerSchedule = nil
	if err := ValidateFilter(filter); err != nil {
		t.Fatalf("optional scene schedule became required: %v", err)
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
