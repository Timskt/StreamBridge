package overlaydata

import (
	"math"
	"strings"
	"testing"

	"streambridge/internal/config"
)

func TestOverlayValuesAndBounds(t *testing.T) {
	o, err := Parse([]byte(`{"sensor":{"t":-0.25,"count":9007199254740993,"flag":false,"name":"门口","bad":"\u0000"}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		field    string
		min, max *float64
		want     string
	}{
		{"sensor.t", new(-0.25), new(0.0), "[-0.25]"},
		{"sensor.t", nil, new(-0.25), " "},
		{"sensor.count", nil, nil, "[9007199254740993]"},
		{"sensor.flag", nil, nil, "[false]"},
		{"sensor.name", nil, nil, "[门口]"},
		{"sensor.name", new(0.0), nil, " "},
		{"sensor.bad", nil, nil, " "},
		{"sensor", nil, nil, " "},
		{"missing.field", nil, nil, " "},
	} {
		selector := &config.OverlayData{Field: tc.field, Prefix: "[", Suffix: "]", Min: tc.min, Max: tc.max}
		if got := o.Text(selector); got != tc.want {
			t.Fatalf("%s got %q, want %q", tc.field, got, tc.want)
		}
	}
	for _, raw := range []string{"", "null", "[]", "{} {}", "{}" + strings.Repeat(" ", 1024), "{\"v\":\"\xff\"}"} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatal("accepted a malformed or oversized reading")
		}
	}
}

func TestOverlayConfiguration(t *testing.T) {
	valid := config.FilterLayer{Type: "text", File: "gate.json", Data: &config.OverlayData{Field: "a.b", Min: new(0.0)}}
	for _, test := range []struct {
		layer config.FilterLayer
		valid bool
	}{
		{valid, true},
		{config.FilterLayer{Type: "text", File: "gate.txt"}, true},
		{config.FilterLayer{Type: "text", Text: "literal"}, true},
		{config.FilterLayer{Type: "text", File: valid.File}, false},
		{config.FilterLayer{Type: "text", File: "gate.txt", Data: valid.Data}, false},
		{config.FilterLayer{Type: "clock", File: valid.File, Data: valid.Data}, false},
		{config.FilterLayer{Type: "text", File: valid.File, Text: "literal", Data: valid.Data}, false},
		{config.FilterLayer{Type: "text", File: valid.File, Data: &config.OverlayData{Field: "a..b"}}, false},
		{config.FilterLayer{Type: "text", File: valid.File, Data: &config.OverlayData{Field: "t", Min: new(math.NaN())}}, false},
		{config.FilterLayer{Type: "text", File: valid.File, Data: &config.OverlayData{Field: "t", Min: new(0.0), Max: new(0.0)}}, false},
	} {
		err := config.ValidateFilter(config.Filter{ID: "test", Layers: []config.FilterLayer{test.layer}})
		if (err == nil) != test.valid {
			t.Fatalf("unexpected validation result for %+v: %v", test.layer, err)
		}
	}
}
