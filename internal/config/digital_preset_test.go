package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDigitalPresetsRoundTripAndBounds(t *testing.T) {
	cfg := validConfig()
	for i := range 128 {
		cfg.DigitalPresets = append(cfg.DigitalPresets, DigitalPreset{ID: fmt.Sprintf("view-%d", i), Name: "大厅左侧", X: 2 * i, Y: 4, Width: 640, Height: 360})
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil || !slices.Equal(parsed.DigitalPresets, cfg.DigitalPresets) {
		t.Fatalf("library round trip: %v", err)
	}
	for _, field := range []string{"filter: x", "action: go", "layers: []", "source: cam", "url: camera"} {
		_, err := ParseTemplate([]byte("digital_presets: [{id: left, width: 320, height: 180, " + field + "}]"))
		if err == nil {
			t.Fatalf("accepted unrelated property %q", field)
		}
	}
	for _, mutate := range []func(*DigitalPreset){
		func(p *DigitalPreset) { p.ID = "" },
		func(p *DigitalPreset) { p.ID = ".." },
		func(p *DigitalPreset) { p.ID = "cam/out" },
		func(p *DigitalPreset) { p.ID = strings.Repeat("x", 65) },
		func(p *DigitalPreset) { p.ID = "view-1" },
		func(p *DigitalPreset) { p.Name = strings.Repeat("中", 43) },
		func(p *DigitalPreset) { p.Name = "A\tB" },
		func(p *DigitalPreset) { p.X = -2 },
		func(p *DigitalPreset) { p.Y = 3 },
		func(p *DigitalPreset) { p.Width = 8194 },
		func(p *DigitalPreset) { p.Height = 0 },
	} {
		next := cfg
		next.DigitalPresets = slices.Clone(cfg.DigitalPresets)
		mutate(&next.DigitalPresets[0])
		if next.Validate() == nil || next.ValidateTemplate() == nil {
			t.Errorf("accepted invalid preset: %+v", next.DigitalPresets[0])
		}
	}
	cfg.DigitalPresets = append(cfg.DigitalPresets, DigitalPreset{ID: "extra", Width: 2, Height: 2})
	if err := cfg.Validate(); err == nil {
		t.Fatal("accepted too many presets")
	}
}

func BenchmarkDigitalPresetValidation(b *testing.B) {
	for _, count := range []int{0, 1, 128} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			presets := make([]DigitalPreset, count)
			for i := range presets {
				presets[i] = DigitalPreset{ID: fmt.Sprintf("view-%d", i), Name: "入口", Width: 640, Height: 360}
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := validateDigitalPresets(presets); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
