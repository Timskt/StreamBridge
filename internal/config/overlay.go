package config

import (
	"errors"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// VariableNamespaces defines the fixed Standard workbench scopes shared by
// overlay validation, workflow grants and editor snapshot restoration.
func VariableNamespaces() []string {
	return []string{"web", "camera", "business"}
}

// OverlayData selects a scalar from a local JSON object. Bounds are half
// open so two layers can assign different colors on either side of a limit.
type OverlayData struct {
	Field    string   `yaml:"field" json:"field"`
	Variable string   `yaml:"variable,omitempty" json:"variable,omitempty"`
	Prefix   string   `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Suffix   string   `yaml:"suffix,omitempty" json:"suffix,omitempty"`
	Min      *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max      *float64 `yaml:"max,omitempty" json:"max,omitempty"`
}

func (d OverlayData) validate() error {
	if d.Field == "" || len(d.Field) > 128 || strings.Count(d.Field, ".") >= 8 ||
		strings.HasPrefix(d.Field, ".") || strings.HasSuffix(d.Field, ".") || strings.Contains(d.Field, "..") {
		return errors.New("data.field requires 1-8 dot-separated keys up to 128 bytes")
	}
	for _, text := range []string{d.Field, d.Variable, d.Prefix, d.Suffix} {
		if len(text) > 128 || !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
			return errors.New("data field, prefix and suffix must be UTF-8 without NUL up to 128 bytes each")
		}
	}
	if d.Variable != "" && d.Field != "value" {
		return errors.New("data.variable bindings require data.field value")
	}
	if d.Variable != "" {
		namespace, key, _ := strings.Cut(d.Variable, ":")
		if !slices.Contains(VariableNamespaces(), namespace) || key == "" || strings.IndexFunc(key, unicode.IsControl) >= 0 {
			return errors.New("data.variable must use web, camera or business and a non-empty key without control characters")
		}
	}
	for _, v := range []*float64{d.Min, d.Max} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
			return errors.New("data bounds must be finite")
		}
	}
	if d.Min != nil && d.Max != nil && *d.Min >= *d.Max {
		return errors.New("data.min must be less than data.max")
	}
	return nil
}
