package config

import (
	"errors"
	"math"
	"time"
)

// Enhancement is optional. It operates on the decoded source before layers,
// including privacy masks, and never changes the original camera stream.
type Enhancement struct {
	Mode            string                   `yaml:"mode" json:"mode"`
	Strength        *int                     `yaml:"strength,omitempty" json:"strength,omitempty"`
	Gamma           float64                  `yaml:"gamma,omitempty" json:"gamma,omitempty"`
	Contrast        int                      `yaml:"contrast,omitempty" json:"contrast,omitempty"`
	Shadows         int                      `yaml:"shadows,omitempty" json:"shadows,omitempty"`
	Highlights      int                      `yaml:"highlights,omitempty" json:"highlights,omitempty"`
	Saturation      int                      `yaml:"saturation,omitempty" json:"saturation,omitempty"`
	Warmth          int                      `yaml:"warmth,omitempty" json:"warmth,omitempty"`
	AutoColor       bool                     `yaml:"auto_color,omitempty" json:"auto_color,omitempty"`
	Denoise         int                      `yaml:"denoise,omitempty" json:"denoise,omitempty"`
	Detail          int                      `yaml:"detail,omitempty" json:"detail,omitempty"`
	Dehaze          int                      `yaml:"dehaze,omitempty" json:"dehaze,omitempty"`
	Deblock         bool                     `yaml:"deblock,omitempty" json:"deblock,omitempty"`
	Stabilize       bool                     `yaml:"stabilize,omitempty" json:"stabilize,omitempty"`
	Model           string                   `yaml:"model,omitempty" json:"model,omitempty"`
	SampleSeconds   int                      `yaml:"sample_seconds,omitempty" json:"sample_seconds,omitempty"`
	Locked          bool                     `yaml:"locked,omitempty" json:"locked,omitempty"`
	OverrideUntil   string                   `yaml:"override_until,omitempty" json:"override_until,omitempty"`
	Reference       int                      `yaml:"reference,omitempty" json:"reference,omitempty"`
	ReferenceFile   string                   `yaml:"reference_file,omitempty" json:"reference_file,omitempty"`
	Baseline        bool                     `yaml:"baseline,omitempty" json:"baseline,omitempty"`
	PersistBaseline bool                     `yaml:"persist_baseline,omitempty" json:"persist_baseline,omitempty"`
	AlertBelow      int                      `yaml:"alert_below,omitempty" json:"alert_below,omitempty"`
	Zones           []EnhancementZone        `yaml:"zones,omitempty" json:"zones,omitempty"`
	Regions         []MeteringRegion         `yaml:"regions,omitempty" json:"regions,omitempty"`
	Environment     *EnhancementEnvironment  `yaml:"environment,omitempty" json:"environment,omitempty"`
	Environments    []EnhancementEnvironment `yaml:"environments,omitempty" json:"environments,omitempty"`
}

// A zone applies to the decoded source, before layers and privacy masks.
// Feather is a percentage of the shorter side of the zone.
type EnhancementZone struct {
	X        float64 `yaml:"x" json:"x"`
	Y        float64 `yaml:"y" json:"y"`
	Width    float64 `yaml:"width" json:"width"`
	Height   float64 `yaml:"height" json:"height"`
	Action   string  `yaml:"action" json:"action"`
	Strength int     `yaml:"strength" json:"strength"`
	Feather  int     `yaml:"feather,omitempty" json:"feather,omitempty"`
}

// MeteringRegion uses percentages of the original frame. If an include
// region exists the meter ignores all other pixels. Exclusions always win.
type MeteringRegion struct {
	X       float64 `yaml:"x" json:"x"`
	Y       float64 `yaml:"y" json:"y"`
	Width   float64 `yaml:"width" json:"width"`
	Height  float64 `yaml:"height" json:"height"`
	Exclude bool    `yaml:"exclude,omitempty" json:"exclude,omitempty"`
}

type EnhancementEnvironment struct {
	Variable string `yaml:"variable" json:"variable"`
	Kind     string `yaml:"kind" json:"kind"`
}

const MaxEnhancementInputs = 3

// Preserve the singular YAML spelling on round trip while presenting one
// bounded set of bindings to the variable store and meter.
func (e *Enhancement) EnvironmentBindings() []EnhancementEnvironment {
	if e == nil {
		return nil
	}
	if e.Environment != nil {
		return []EnhancementEnvironment{*e.Environment}
	}
	return e.Environments
}

const MeterWidth, MeterHeight = 64, 36

func (e *Enhancement) Interval() int {
	if e.SampleSeconds == 0 {
		return 2
	}
	return e.SampleSeconds
}

func (e *Enhancement) StrengthPercent() int {
	if e.Strength == nil {
		return 65
	}
	return *e.Strength
}

func (e *Enhancement) MeterMask() [MeterWidth * MeterHeight]bool {
	var mask [MeterWidth * MeterHeight]bool
	includeAll := true
	for _, region := range e.Regions {
		if !region.Exclude {
			includeAll = false
			break
		}
	}
	for i := range mask {
		x, y := (float64(i%MeterWidth)+0.5)*100/MeterWidth, (float64(i/MeterWidth)+0.5)*100/MeterHeight
		mask[i] = includeAll
		for _, r := range e.Regions {
			if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
				mask[i] = !r.Exclude
				if r.Exclude {
					break
				}
			}
		}
	}
	return mask
}

func (e *Enhancement) validate() error {
	if e == nil {
		return nil
	}
	switch e.Mode {
	case "auto", "manual", "analyze":
	default:
		return errors.New("enhancement mode must be auto, manual or analyze")
	}
	if e.StrengthPercent() < 0 || e.StrengthPercent() > 100 || (e.Gamma != 0 && !(e.Gamma >= 0.72 && e.Gamma <= 2.28)) ||
		e.Contrast < -24 || e.Contrast > 24 || e.Shadows < -100 || e.Shadows > 100 || e.Highlights < 0 || e.Highlights > 100 ||
		e.Saturation < -100 || e.Saturation > 100 || e.Warmth < -100 || e.Warmth > 100 {
		return errors.New("enhancement strength and highlights require 0-100, gamma 0.72-2.28, contrast -24 to 24, shadows, saturation and warmth -100 to 100")
	}
	if e.SampleSeconds < 0 || e.SampleSeconds > 60 || e.Reference < 0 || e.Reference > math.MaxInt32 {
		return errors.New("enhancement sample_seconds requires 1-60 or zero for default and reference 0-2147483647")
	}
	if e.PersistBaseline && !e.Baseline {
		return errors.New("enhancement persist_baseline requires baseline")
	}
	if e.ReferenceFile != "" && (e.Reference != 0 || !validAssetName(e.ReferenceFile) || assetVersionKind(e.ReferenceFile) != "image") {
		return errors.New("enhancement reference_file requires a single local PNG or JPEG instead of a statistical reference")
	}
	if e.AlertBelow < 0 || e.AlertBelow > 100 || e.Denoise < 0 || e.Denoise > 100 || e.Detail < 0 || e.Detail > 100 || e.Dehaze < 0 || e.Dehaze > 100 {
		return errors.New("enhancement alert_below, denoise, detail and dehaze must be 0-100")
	}
	if e.Model != "" && e.Model != "lowlight" && e.Model != "sr2x" {
		return errors.New("enhancement model must be lowlight or sr2x")
	}
	if len(e.Zones) > 4 {
		return errors.New("enhancement supports at most four local zones")
	}
	var area float64
	for _, z := range e.Zones {
		if !(z.X >= 0 && z.Y >= 0 && z.Width >= 1 && z.Height >= 1 && z.X+z.Width <= 100 && z.Y+z.Height <= 100) ||
			z.Strength < 1 || z.Strength > 100 || z.Feather < 0 || z.Feather > 50 {
			return errors.New("enhancement zone must fit the frame, with sides at least 1%, strength 1-100 and feather 0-50")
		}
		switch z.Action {
		case "shadows", "highlights", "detail", "original":
		default:
			return errors.New("enhancement zone must use shadows, highlights, detail or original")
		}
		area += z.Width * z.Height
	}
	if area > 10000 {
		return errors.New("total enhancement zone area exceeds one frame")
	}
	if e.OverrideUntil != "" {
		if _, err := time.Parse(time.RFC3339, e.OverrideUntil); err != nil || e.Mode != "auto" || e.Locked {
			return errors.New("enhancement override_until requires an RFC3339 timestamp and unlocked auto mode")
		}
	}
	if e.Locked && e.Mode != "auto" {
		return errors.New("enhancement lock requires auto mode")
	}
	if len(e.Environments) > MaxEnhancementInputs || e.Environment != nil && e.Environments != nil {
		return errors.New("enhancement requires either environment or up to three environments")
	}
	bindings := e.EnvironmentBindings()
	for i, binding := range bindings {
		switch binding.Kind {
		case "lux", "daylight", "weather":
		default:
			return errors.New("enhancement environment kind must be lux, daylight or weather")
		}
		if _, err := (AppearanceCondition{Key: binding.Variable, Operator: "exists"}).compile(); err != nil {
			return errors.New("enhancement requires a valid namespace:key variable")
		}
		for _, prior := range bindings[:i] {
			if prior.Kind == binding.Kind || prior.Variable == binding.Variable {
				return errors.New("enhancement environment kind and variable must each be unique")
			}
		}
	}
	if len(e.Regions) > 8 {
		return errors.New("enhancement supports at most 8 metering regions")
	}
	if len(e.Regions) > 0 {
		for _, r := range e.Regions {
			if !(r.X >= 0 && r.Y >= 0 && r.Width > 0 && r.Height > 0 && r.X+r.Width <= 100 && r.Y+r.Height <= 100) {
				return errors.New("enhancement regions must fit the source in percentages")
			}
		}
		count := 0
		for _, ok := range e.MeterMask() {
			if ok {
				count++
			}
		}
		if count < 64 {
			return errors.New("enhancement regions must leave at least 64 samples")
		}
	}
	return nil
}
