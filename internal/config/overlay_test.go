package config

import (
	"strings"
	"testing"
)

func TestVariableOverlayBindingValidation(t *testing.T) {
	base := Filter{ID: "sensor", Layers: []FilterLayer{{
		Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:temperature"},
	}}}
	if err := ValidateFilter(base); err != nil {
		t.Fatalf("valid variable binding failed: %v", err)
	}
	for _, namespace := range []string{"camera", "business"} {
		base.Layers[0].Data.Variable = namespace + ":temperature"
		if err := ValidateFilter(base); err != nil {
			t.Fatalf("valid binding in %q: %v", namespace, err)
		}
	}
	for _, test := range []struct {
		name   string
		layers []FilterLayer
	}{
		{name: "unknown namespace", layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "other:temperature"}}}},
		{name: "empty key", layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:"}}}},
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
	config := validConfig()
	config.Filters = []Filter{
		{ID: "one", Layers: []FilterLayer{{Type: "text", File: "sensor.json", Data: &OverlayData{Field: "value", Variable: "web:temperature"}}}},
		{ID: "two", Layers: []FilterLayer{{Type: "text", File: "other.json", Data: &OverlayData{Field: "value", Variable: "web:humidity"}}}},
	}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	config.Filters[1].Layers[0].File = "Sensor.JSON"
	if err := ValidateFilter(Filter{ID: "combined", Layers: []FilterLayer{config.Filters[0].Layers[0], config.Filters[1].Layers[0]}}); err == nil {
		t.Fatal("accepted conflicting case aliases within a template")
	}
	if err := config.Validate(); err == nil || !strings.Contains(err.Error(), "cannot bind to multiple variables") {
		t.Fatalf("case alias not diagnosed: %v", err)
	}
	config.Filters[1].Layers[0].File = "sensor.json"
	if err := config.Validate(); err == nil {
		t.Fatal("accepted one JSON file bound to different variables across filters")
	}
}
