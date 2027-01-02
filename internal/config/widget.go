package config

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxWidgetQRTextBytes = 96

// CanvasWidget describes a bounded video overlay. A QR code may use fixed
// text. Variable values are copied from the approved memory store at runtime.
type CanvasWidget struct {
	Kind      string   `yaml:"kind" json:"kind"`
	Variable  string   `yaml:"variable,omitempty" json:"variable,omitempty"`
	Text      string   `yaml:"text,omitempty" json:"text,omitempty"`
	Title     string   `yaml:"title,omitempty" json:"title,omitempty"`
	Unit      string   `yaml:"unit,omitempty" json:"unit,omitempty"`
	Min       float64  `yaml:"min,omitempty" json:"min,omitempty"`
	Max       *float64 `yaml:"max,omitempty" json:"max,omitempty"`
	RefreshMS int      `yaml:"refresh_ms,omitempty" json:"refresh_ms,omitempty"`
}

func (w *CanvasWidget) IsQR() bool { return w != nil && w.Kind == "qr" }

func (w *CanvasWidget) FixedQR() bool { return w.IsQR() && w.Variable == "" }

func ValidWidgetQRText(value string) bool {
	return len(value) <= MaxWidgetQRTextBytes && utf8.ValidString(value) &&
		strings.TrimSpace(value) != "" && strings.IndexFunc(value, widgetControl) < 0
}

func (w *CanvasWidget) Range() (float64, float64) {
	if w.Max == nil {
		return w.Min, 100
	}
	return w.Min, *w.Max
}

func (f Filter) validateWidgetBudget() error {
	var count, pixels int
	for _, layer := range f.AllLayers() {
		if !layer.Disabled && layer.Type == "widget" {
			count++
			pixels += layer.Width * layer.Height
		}
	}
	if count > 6 || pixels > 512000 {
		return errors.New("a filter supports at most six enabled widgets and 512000 total widget pixels across all scenes")
	}
	return nil
}

func validateWidgetLayer(l FilterLayer) error {
	w := l.Widget
	if l.Type != "widget" {
		if w != nil {
			return errors.New("widget settings require a widget layer")
		}
		return nil
	}
	if w == nil || l.Text != "" || l.File != "" || l.Size != 0 || l.Width < 96 || l.Width > 640 || l.Height < 64 || l.Height > 360 || (l.Width|l.Height)&1 != 0 {
		return errors.New("widget layers require settings and even dimensions of 96-640 by 64-360 without a text or file asset")
	}
	if w.RefreshMS != 0 && (w.RefreshMS < 500 || w.RefreshMS > 10000) {
		return errors.New("widget refresh_ms must be 500-10000 or zero for the default")
	}
	if w.IsQR() {
		if l.Width < 160 || l.Height < 160 || l.Color != "" || l.Font != "" ||
			w.Title != "" || w.Unit != "" || w.Min != 0 || w.Max != nil {
			return errors.New("QR widgets require a black-and-white panel of at least 160 by 160 with no font, title, units or scale")
		}
		if w.FixedQR() {
			if w.RefreshMS != 0 || !ValidWidgetQRText(w.Text) {
				return errors.New("fixed QR widgets require 1 to 96 UTF-8 text bytes without control characters and must omit refresh_ms")
			}
			return nil
		}
	} else if w.Text != "" {
		return errors.New("fixed widget text requires a QR widget")
	}
	if _, err := (AppearanceCondition{Key: w.Variable, Operator: "exists"}).compile(); err != nil {
		return errors.New("widget requires a valid namespace:key variable")
	}
	for _, value := range []string{w.Title, w.Unit} {
		if len(value) > 64 || !utf8.ValidString(value) || strings.IndexFunc(value, widgetControl) >= 0 {
			return errors.New("widget title and unit must be at most 64 UTF-8 bytes without control characters")
		}
	}
	switch w.Kind {
	case "qr":
		if w.Text != "" {
			return errors.New("QR widget text and variable are mutually exclusive")
		}
	case "table", "alerts":
		if w.Unit != "" || w.Min != 0 || w.Max != nil {
			return errors.New("widget units and limits require a numeric widget")
		}
	case "line", "gauge", "progress":
		minimum, maximum := w.Range()
		if !(minimum >= -1e12 && maximum <= 1e12 && minimum < maximum) {
			return errors.New("widget min and max must be increasing between -1e12 and 1e12")
		}
	default:
		return errors.New("widget kind must be table, line, gauge, progress, alerts or qr")
	}
	return nil
}

func widgetControl(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func (f Filter) WidgetVariableKeys() []string {
	var keys []string
	visit := func(layers []FilterLayer) {
		for _, layer := range layers {
			if layer.Type == "widget" && !layer.Disabled && layer.Widget != nil && layer.Widget.Variable != "" {
				keys = append(keys, layer.Widget.Variable)
			}
		}
	}
	visit(f.Layers)
	for _, scene := range f.Scenes {
		visit(scene.Layers)
	}
	for _, scene := range f.DirectorScenes {
		visit(scene.Layers)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}
