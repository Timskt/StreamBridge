package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestScheduledFilterLayers(t *testing.T) {
	const source = `id: night
width: 640
mute: true
layers:
  - {type: mask, width: 48, height: 48}
scenes:
  - schedule: {time_zone: Asia/Shanghai, days: [mon], start: "22:00", end: "02:00"}
    layers:
      - {type: clock}
      - {type: denoise, disabled: true}
  - schedule: {time_zone: UTC, days: [mon], start: "17:00", end: "19:00"}
    layers:
      - {type: text, file: night.txt}
`
	var f Filter
	if err := yaml.Unmarshal([]byte(source), &f); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip Filter
	if err := json.Unmarshal(data, &roundtrip); err != nil || !reflect.DeepEqual(f, roundtrip) {
		t.Fatalf("scenes lost in JSON roundtrip: %v", err)
	}
	// Templates are shared by source workers. Resolving a scene must not
	// append into spare capacity owned by the configuration.
	base := make([]FilterLayer, 4)
	copy(base, f.Layers)
	f.Layers = base[:1]
	p, err := CompileFilter(f)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Scheduled() || len(f.AllLayers()) != 4 {
		t.Fatal("missing scene configuration")
	}
	mask, clock, text := f.Layers[0], f.Scenes[0].Layers[0], f.Scenes[1].Layers[0]
	for _, tc := range []struct {
		hour int
		want []FilterLayer
	}{
		{13, []FilterLayer{mask}},
		{14, []FilterLayer{mask, clock}},
		{17, []FilterLayer{mask, clock, text}},
		{18, []FilterLayer{mask, text}},
		{19, []FilterLayer{mask}},
	} {
		active := p.At(time.Date(2026, 12, 21, tc.hour, 0, 0, 0, time.UTC))
		if !slices.Equal(active.Layers, tc.want) || len(active.Scenes) != 0 || active.Width != 640 || !active.Mute {
			t.Fatalf("wrong effective layers or settings at %02d:00 UTC: %+v", tc.hour, active)
		}
	}
	if base[1] != (FilterLayer{}) || base[2] != (FilterLayer{}) {
		t.Fatal("scene selection wrote into shared layer storage")
	}
}

func TestScheduledFilterValidation(t *testing.T) {
	window := Schedule{TimeZone: "UTC", Days: []string{"wed"}, Start: "08:00", End: "18:00"}
	layers := slices.Repeat([]FilterLayer{{Type: "clock"}}, 32)
	f := Filter{ID: "valid", Layers: layers[:31], Scenes: []FilterScene{{Schedule: window, Layers: layers[:1]}}}
	if err := ValidateFilter(f); err != nil {
		t.Fatal(err)
	}
	for _, scene := range []FilterScene{
		{Schedule: window},
		{Layers: layers[:1]},
		{Schedule: window, Layers: layers[:2]},
		{Schedule: window, Layers: []FilterLayer{{Type: "mask"}}},
		{Schedule: window, Layers: []FilterLayer{{Type: "image", File: "../unsafe.png"}}},
	} {
		f.Scenes[0] = scene
		if err := ValidateFilter(f); err == nil {
			t.Errorf("accepted invalid scene %+v", scene)
		}
	}
}
