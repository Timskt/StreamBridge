package config

import (
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

// OverlayData selects a scalar from a local JSON object. Bounds are half
// open so two layers can assign different colors on either side of a limit.
type OverlayData struct {
	Field  string   `yaml:"field" json:"field"`
	Prefix string   `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Suffix string   `yaml:"suffix,omitempty" json:"suffix,omitempty"`
	Min    *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max    *float64 `yaml:"max,omitempty" json:"max,omitempty"`
}

func (d OverlayData) validate() error {
	if d.Field == "" || len(d.Field) > 128 || strings.Count(d.Field, ".") >= 8 ||
		strings.HasPrefix(d.Field, ".") || strings.HasSuffix(d.Field, ".") || strings.Contains(d.Field, "..") {
		return errors.New("data.field requires 1-8 dot-separated keys up to 128 bytes")
	}
	for _, text := range []string{d.Field, d.Prefix, d.Suffix} {
		if len(text) > 128 || !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
			return errors.New("data field, prefix and suffix must be UTF-8 without NUL up to 128 bytes each")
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
