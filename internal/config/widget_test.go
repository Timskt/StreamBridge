package config

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCanvasWidgetRoundTrip(t *testing.T) {
	layer := func(kind, key string) FilterLayer {
		return FilterLayer{Type: "widget", Width: 240, Height: 120, Anchor: "center", XPercent: new(50.0), Opacity: new(0.85),
			Font: "panel.ttc", Color: "#11cc77", Widget: &CanvasWidget{Kind: kind, Variable: key, Title: "监测", RefreshMS: 500}}
	}
	f := Filter{ID: "board", Layers: []FilterLayer{layer("progress", "business:load"), layer("line", "business:history"), layer("table", "camera:device")},
		Scenes:         []FilterScene{{Schedule: Schedule{TimeZone: "UTC", Days: []string{"mon"}, Start: "06:00", End: "09:00"}, Layers: []FilterLayer{layer("alerts", "web:alarm")}}},
		DirectorScenes: []DirectorScene{{ID: "meter", Audio: "camera", Layers: []FilterLayer{layer("gauge", "business:load"), layer("alerts", "camera:hidden")}}},
	}
	f.DirectorScenes[0].Layers[1].Disabled = true
	f.Layers[0].Widget.Min, f.Layers[0].Widget.Max, f.Layers[0].Widget.Unit = -100, new(0.0), "°C"
	if err := ValidateFilter(f); err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(f)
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
	if err = json.Unmarshal(data, &api); err != nil || !reflect.DeepEqual(f, api) {
		t.Fatalf("widget YAML and API mismatch: %v", err)
	}
	cfg := Config{Filters: []Filter{api}}
	if !cfg.ReferencesAsset("PANEL.ttc") || !api.Layers[0].AppearanceEligible() {
		t.Fatal("missing asset or appearance registration")
	}
	want := []string{"business:history", "business:load", "camera:device", "web:alarm"}
	if keys := api.WidgetVariableKeys(); !slices.Equal(keys, want) {
		t.Fatalf("widget keys %v", keys)
	}
	keys := cfg.AppearanceVariableKeys()
	for _, key := range want {
		if _, ok := keys[key]; !ok || len(keys) != len(want) {
			t.Fatalf("unexpected gateway subscriptions %v", keys)
		}
	}
	if min, max := api.Layers[0].Widget.Range(); min != -100 || max != 0 {
		t.Fatal("explicit zero maximum lost")
	}
	if min, max := api.Layers[1].Widget.Range(); min != 0 || max != 100 {
		t.Fatal("default scale lost")
	}
}

func TestCanvasWidgetValidation(t *testing.T) {
	layer := func() FilterLayer {
		return FilterLayer{Type: "widget", Width: 96, Height: 64, Widget: &CanvasWidget{Kind: "gauge", Variable: "business:rpm"}}
	}
	for i, edit := range []func(*FilterLayer){
		func(l *FilterLayer) { l.Widget = nil },
		func(l *FilterLayer) { l.Type = "box" },
		func(l *FilterLayer) { l.Widget.Variable = "other:reading" },
		func(l *FilterLayer) { l.Widget.Variable = "web:bad\nkey" },
		func(l *FilterLayer) { l.Widget.Kind = "graph" },
		func(l *FilterLayer) { l.Widget.Title = "温度\u202e" },
		func(l *FilterLayer) { l.Widget.Unit = strings.Repeat("温", 22) },
		func(l *FilterLayer) { l.Widget.Min = math.NaN() },
		func(l *FilterLayer) { l.Widget.Max = new(0.0) },
		func(l *FilterLayer) { l.Widget.Max = new(math.Inf(1)) },
		func(l *FilterLayer) { l.Widget.RefreshMS = 499 },
		func(l *FilterLayer) { l.Widget.RefreshMS = 10001 },
		func(l *FilterLayer) { l.Widget.Kind, l.Widget.Unit = "table", "km" },
		func(l *FilterLayer) { l.Widget.Kind, l.Widget.Max = "alerts", new(100.0) },
		func(l *FilterLayer) { l.File = "example.json" },
		func(l *FilterLayer) { l.Width = 97 },
		func(l *FilterLayer) { l.Height = 62 },
		func(l *FilterLayer) { l.Height = 362 },
		func(l *FilterLayer) { l.Width = 642 },
	} {
		l := layer()
		edit(&l)
		if err := ValidateFilter(Filter{ID: "board", Layers: []FilterLayer{l}}); err == nil {
			t.Errorf("accepted invalid widget case %d", i)
		}
	}
	l := layer()
	f := Filter{ID: "board", Layers: []FilterLayer{l, l, l, l, l, l}, DirectorScenes: []DirectorScene{{ID: "extra", Audio: "camera", Layers: []FilterLayer{l}}}}
	if err := ValidateFilter(f); err == nil || !strings.Contains(err.Error(), "six enabled widgets") {
		t.Fatalf("count budget: %v", err)
	}
	f.Layers = f.Layers[:2]
	for i := range f.Layers {
		f.Layers[i].Width, f.Layers[i].Height = 640, 360
	}
	f.DirectorScenes[0].Layers[0] = f.Layers[0]
	if err := ValidateFilter(f); err == nil || !strings.Contains(err.Error(), "512000") {
		t.Fatalf("pixel budget: %v", err)
	}
	f.DirectorScenes[0].Layers[0].Disabled = true
	if err := ValidateFilter(f); err != nil {
		t.Fatal(err)
	}
}

func TestCanvasWidgetQRRoundTripAndBounds(t *testing.T) {
	const fixedText = "北门值守 https://example.invalid/notice"
	var spec Filter
	if err := yaml.Unmarshal([]byte(`id: qr-board
layers:
  - {type: widget, width: 192, height: 180, widget: {kind: qr, text: '`+fixedText+`'}}
  - {type: widget, width: 160, height: 160, widget: {kind: qr, variable: 'business:notice', refresh_ms: 500}}
`), &spec); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFilter(spec); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var api Filter
	if err := json.Unmarshal(data, &api); err != nil || !reflect.DeepEqual(spec, api) {
		t.Fatal("QR configuration changed between YAML and JSON", err)
	}
	keys := (&Config{Filters: []Filter{api}}).AppearanceVariableKeys()
	if _, ok := keys["business:notice"]; !ok || len(keys) != 1 || !api.Layers[0].Widget.FixedQR() {
		t.Fatal("invalid QR binding registration")
	}
	for name, edit := range map[string]func(*FilterLayer){
		"missing":        func(l *FilterLayer) { l.Widget.Text = "" },
		"whitespace":     func(l *FilterLayer) { l.Widget.Text = "  " },
		"long":           func(l *FilterLayer) { l.Widget.Text = strings.Repeat("码", 33) },
		"control":        func(l *FilterLayer) { l.Widget.Text = "invalid\nline" },
		"format control": func(l *FilterLayer) { l.Widget.Text = "invalid‮value" },
		"utf8":           func(l *FilterLayer) { l.Widget.Text = string([]byte{0xff}) },
		"mixed":          func(l *FilterLayer) { l.Widget.Variable = "web:qr" },
		"fixed refresh":  func(l *FilterLayer) { l.Widget.RefreshMS = 500 },
		"small":          func(l *FilterLayer) { l.Height = 158 },
		"color":          func(l *FilterLayer) { l.Color = "#ffffff" },
		"font":           func(l *FilterLayer) { l.Font = "font.ttf" },
		"title":          func(l *FilterLayer) { l.Widget.Title = "Title" },
		"limits":         func(l *FilterLayer) { l.Widget.Max = new(100.0) },
		"other kind":     func(l *FilterLayer) { l.Widget.Kind, l.Widget.Variable = "table", "web:qr" },
	} {
		t.Run(name, func(t *testing.T) {
			layer, widget := api.Layers[0], *api.Layers[0].Widget
			layer.Widget = &widget
			edit(&layer)
			if err := validateWidgetLayer(layer); err == nil {
				t.Fatal("accepted invalid QR widget")
			}
		})
	}
	if !ValidWidgetQRText(strings.Repeat("码", 32)) {
		t.Fatal("rejected exactly 96 UTF-8 bytes")
	}
}
