package config

import "testing"

func TestVariableOverlayBindingValidation(t *testing.T) {
	base := Filter{ID: "sensor", Layers: []FilterLayer{{
		Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:temperature"},
	}}}
	if err := ValidateFilter(base); err != nil {
		t.Fatalf("valid variable binding failed: %v", err)
	}
	for _, test := range []struct {
		name   string
		layers []FilterLayer
	}{
		{name: "field path", layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "sensor.temperature", Variable: "web:temperature"}}}},
		{name: "unqualified", layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "temperature"}}}},
		{name: "different bindings share file", layers: []FilterLayer{
			{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:temperature"}},
			{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:humidity"}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateFilter(Filter{ID: "sensor", Layers: test.layers}); err == nil {
				t.Fatal("accepted invalid variable binding")
			}
		})
	}
}

func TestConfigRejectsCrossFilterVariableAssetConflict(t *testing.T) {
	config := Config{
		LogLevel: "info",
		Filters: []Filter{
			{ID: "one", Layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:temperature"}}}},
			{ID: "two", Layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:humidity"}}}},
		},
	}
	if err := config.Validate(); err == nil {
		t.Fatal("accepted one JSON file bound to different variables across filters")
	}
}
