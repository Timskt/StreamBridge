package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"streambridge/internal/jsonvalue"
)

// AppearanceRule configures a visual layer, a template's optional effects or
// a director scene. IDs are stable across edits and unique within a template.
type AppearanceRule struct {
	ID                 string               `yaml:"id" json:"id"`
	Mode               string               `yaml:"mode" json:"mode"`
	StartAt            string               `yaml:"start_at,omitempty" json:"start_at,omitempty"`
	Calendar           *Schedule            `yaml:"calendar,omitempty" json:"calendar,omitempty"`
	IntervalSeconds    int                  `yaml:"interval_seconds,omitempty" json:"interval_seconds,omitempty"`
	MinIntervalSeconds int                  `yaml:"min_interval_seconds,omitempty" json:"min_interval_seconds,omitempty"`
	MaxIntervalSeconds int                  `yaml:"max_interval_seconds,omitempty" json:"max_interval_seconds,omitempty"`
	Variable           *AppearanceCondition `yaml:"variable,omitempty" json:"variable,omitempty"`
	Event              string               `yaml:"event,omitempty" json:"event,omitempty"`
	DurationSeconds    int                  `yaml:"duration_seconds,omitempty" json:"duration_seconds,omitempty"`
	Playback           string               `yaml:"playback,omitempty" json:"playback,omitempty"`
	Repeat             string               `yaml:"repeat,omitempty" json:"repeat,omitempty"`
	CooldownMS         int                  `yaml:"cooldown_ms,omitempty" json:"cooldown_ms,omitempty"`
	DebounceMS         int                  `yaml:"debounce_ms,omitempty" json:"debounce_ms,omitempty"`
}

// Value is a string literal for equality and a decimal for numeric ordering.
// Missing or expired variables never satisfy a condition.
type AppearanceCondition struct {
	Key      string `yaml:"key" json:"key"`
	Operator string `yaml:"operator" json:"operator"`
	Value    string `yaml:"value,omitempty" json:"value,omitempty"`
}

type AppearancePlan struct {
	Rule     AppearanceRule
	Start    time.Time
	Calendar *ScheduleMatcher
	operand  *big.Rat
}

// ValidateAppearance checks one rule in its media scope. The simulator and
// saved templates use the same trigger, playback and duration requirements.
func ValidateAppearance(rule AppearanceRule, video bool) error {
	if _, err := CompileAppearance(rule); err != nil {
		return err
	}
	if rule.Playback != "" && !video {
		return errors.New("appearance playback requires a video layer in its scope")
	}
	switch rule.Mode {
	case "once", "interval", "random", "event":
		if rule.DurationSeconds == 0 && rule.Playback != "once" {
			return errors.New("point appearance requires duration_seconds or once video playback")
		}
	}
	return nil
}

// time.Parse accepts single-digit hours, a decimal comma, overflowing
// offsets and extra digits it silently truncates. A trigger must round-trip
// exactly at the precision of the live clock.
func parseAppearanceStart(value string) (time.Time, bool) {
	const whole = len("2006-01-02T15:04:05")
	if len(value) < whole+1 || len(value) > whole+10+6 || value[13] != ':' {
		return time.Time{}, false
	}
	start, err := time.Parse(time.RFC3339, value)
	if err != nil || start.Year() < 1970 {
		return time.Time{}, false
	}
	zone := len(value) - 1
	if value[zone] != 'Z' {
		zone -= 5 // ±HH:MM
		if value[zone+1:zone+3] > "23" || value[zone+4:] > "59" {
			return time.Time{}, false
		}
	}
	if zone > whole && (value[whole] != '.' || zone > whole+10) {
		return time.Time{}, false
	}
	return start, true
}

func CompileAppearance(rule AppearanceRule) (*AppearancePlan, error) {
	if !ValidAppearanceToken(rule.ID, 48) {
		return nil, errors.New("appearance id must be a token of 1-48 bytes")
	}
	if rule.DurationSeconds < 0 || rule.DurationSeconds > 3600 || rule.CooldownMS < 0 || rule.CooldownMS > 600000 || rule.DebounceMS < 0 || rule.DebounceMS > 60000 {
		return nil, errors.New("appearance timing exceeds its limit")
	}
	switch rule.Playback {
	case "", "once", "loop":
	default:
		return nil, errors.New("appearance playback must be once or loop")
	}
	switch rule.Repeat {
	case "", "ignore", "extend", "restart":
	default:
		return nil, errors.New("appearance repeat must be ignore, extend or restart")
	}
	if rule.Repeat == "extend" && rule.DurationSeconds == 0 {
		return nil, errors.New("appearance repeat extend requires duration_seconds")
	}
	p := &AppearancePlan{Rule: rule}
	if rule.StartAt != "" {
		start, ok := parseAppearanceStart(rule.StartAt)
		if !ok {
			return nil, errors.New("appearance start_at must be RFC 3339 with a timezone")
		}
		p.Start = start
	}
	if rule.Calendar != nil {
		calendar, err := CompileSchedule(*rule.Calendar)
		if err != nil {
			return nil, fmt.Errorf("appearance calendar: %w", err)
		}
		p.Calendar = calendar
		schedule := *rule.Calendar
		schedule.Days = slices.Clone(schedule.Days)
		schedule.IncludeDates = slices.Clone(schedule.IncludeDates)
		schedule.ExcludeDates = slices.Clone(schedule.ExcludeDates)
		p.Rule.Calendar = &schedule
	}
	if rule.Mode != "interval" && rule.IntervalSeconds != 0 || rule.Mode != "random" && (rule.MinIntervalSeconds != 0 || rule.MaxIntervalSeconds != 0) {
		return nil, errors.New("appearance intervals must match the trigger mode")
	}
	if (rule.Mode == "variable") != (rule.Variable != nil) || (rule.Mode == "event") != (rule.Event != "") {
		return nil, errors.New("appearance variable or event must match the trigger mode")
	}
	if rule.Mode != "once" && rule.Mode != "interval" && rule.Mode != "random" && !p.Start.IsZero() {
		return nil, errors.New("appearance start_at requires once, interval or random mode")
	}
	switch rule.Mode {
	case "always":
		if p.Calendar != nil || rule.DurationSeconds != 0 || rule.CooldownMS != 0 || rule.DebounceMS != 0 || rule.Repeat != "" || rule.Playback == "once" {
			return nil, errors.New("always appearance cannot have scheduling or repeat modifiers")
		}
	case "manual":
	case "once":
		if p.Start.IsZero() || p.Calendar != nil {
			return nil, errors.New("once appearance requires start_at without a calendar")
		}
	case "calendar":
		if p.Calendar == nil {
			return nil, errors.New("calendar appearance requires a calendar")
		}
	case "interval":
		if rule.IntervalSeconds < 1 || rule.IntervalSeconds > 86400 || (p.Calendar == nil && p.Start.IsZero()) {
			return nil, errors.New("interval appearance requires 1-86400 seconds and start_at or calendar")
		}
	case "random":
		if rule.MinIntervalSeconds < 1 || rule.MaxIntervalSeconds < rule.MinIntervalSeconds || rule.MaxIntervalSeconds > 86400 || (p.Calendar == nil && p.Start.IsZero()) {
			return nil, errors.New("random appearance requires ordered intervals of 1-86400 seconds and start_at or calendar")
		}
	case "variable":
		condition := *rule.Variable
		operand, err := condition.compile()
		if err != nil {
			return nil, err
		}
		p.Rule.Variable = &condition
		p.operand = operand
	case "event":
		if !ValidAppearanceToken(rule.Event, 64) {
			return nil, errors.New("appearance event must be a token of 1-64 bytes")
		}
	default:
		return nil, errors.New("unsupported appearance trigger mode")
	}
	return p, nil
}

func ValidAppearanceToken(value string, maxBytes int) bool {
	return len(value) <= maxBytes && safeSIPToken.MatchString(value) && value != "." && value != ".."
}

func (c AppearanceCondition) compile() (*big.Rat, error) {
	namespace, key, _ := strings.Cut(c.Key, ":")
	if !slices.Contains(VariableNamespaces(), namespace) || key == "" || len(key) > 128 ||
		!utf8.ValidString(key) || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return nil, errors.New("appearance variable key must use a configured namespace and bounded key")
	}
	if len(c.Value) > 256 || !utf8.ValidString(c.Value) || strings.IndexByte(c.Value, 0) >= 0 {
		return nil, errors.New("appearance condition value must be 0-256 UTF-8 bytes without NUL")
	}
	switch c.Operator {
	case "exists":
		if c.Value != "" {
			return nil, errors.New("appearance exists condition does not use a value")
		}
	case "eq", "ne":
	case "gt", "ge", "lt", "le":
		value, ok := jsonvalue.Number(c.Value)
		if !ok {
			return nil, errors.New("appearance ordering condition requires a bounded JSON number")
		}
		return value, nil
	default:
		return nil, errors.New("unsupported appearance condition operator")
	}
	return nil, nil
}

// MatchesVariable evaluates the source value used by both live rules and
// simulation. An empty slice represents a missing or expired value.
func (p *AppearancePlan) MatchesVariable(raw []byte) bool {
	condition := p.Rule.Variable
	if condition == nil || len(raw) > 4096 || !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	if condition.Operator == "exists" {
		return true
	}
	raw = bytes.TrimSpace(raw)
	if raw[0] == 'n' || raw[0] == '[' || raw[0] == '{' {
		return false
	}
	if condition.Operator == "eq" || condition.Operator == "ne" {
		text := string(raw)
		if raw[0] == '"' && json.Unmarshal(raw, &text) != nil {
			return false
		}
		return (text == condition.Value) == (condition.Operator == "eq")
	}
	value, ok := jsonvalue.Number(string(raw))
	if !ok {
		return false
	}
	order := value.Cmp(p.operand)
	switch condition.Operator {
	case "gt":
		return order > 0
	case "ge":
		return order >= 0
	case "lt":
		return order < 0
	case "le":
		return order <= 0
	}
	return false
}

// AppearanceByID lists original rules before media compilation. An explicitly
// disabled layer is omitted, so it cannot trigger its parent scene.
func (f Filter) AppearanceByID() map[string]*AppearanceRule {
	var rules map[string]*AppearanceRule
	add := func(rule *AppearanceRule) {
		if rule == nil {
			return
		}
		if rules == nil {
			rules = make(map[string]*AppearanceRule)
		}
		rules[rule.ID] = rule
	}
	f.visitAppearances(func(rule *AppearanceRule, _, _ bool) error {
		add(rule)
		return nil
	}, false)
	return rules
}

// AppearanceVariableKeys returns the deduplicated names the runtime needs to
// mirror from its automation variable store.
func (c *Config) AppearanceVariableKeys() map[string]struct{} {
	var keys map[string]struct{}
	if c == nil {
		return nil
	}
	for _, f := range c.Filters {
		_ = f.visitAppearances(func(rule *AppearanceRule, _, _ bool) error {
			if rule.Variable != nil {
				if keys == nil {
					keys = make(map[string]struct{})
				}
				keys[rule.Variable.Key] = struct{}{}
			}
			return nil
		}, false)
	}
	return keys
}

// Geometry and privacy effects are never dropped by a template-wide gate.
// Changing geometry ahead of an existing mask could expose its subject.
func (l FilterLayer) AppearanceEligible() bool {
	switch l.Type {
	case "text", "clock", "image", "video", "box", "eq", "sharpen", "denoise", "dehaze":
		return true
	default:
		return false
	}
}

func (f Filter) validateAppearances() error {
	seen := make(map[string]struct{})
	playback := false
	return f.visitAppearances(func(rule *AppearanceRule, video, disabled bool) error {
		if len(seen) == 0 && !ValidAppearanceToken(f.ID, 128) {
			return errors.New("filters with appearance rules require a token id of 1-128 bytes")
		}
		if _, exists := seen[rule.ID]; exists {
			return fmt.Errorf("duplicate appearance id %q", rule.ID)
		}
		seen[rule.ID] = struct{}{}
		if err := ValidateAppearance(*rule, video); err != nil {
			return err
		}
		if rule.Playback != "" && !disabled {
			if playback {
				return errors.New("choose a single appearance rule to control video playback")
			}
			playback = true
		}
		return nil
	}, true)
}

func (f Filter) visitAppearances(visit func(rule *AppearanceRule, video, disabled bool) error, includeDisabled bool) error {
	hasVideo := func(layers []FilterLayer) bool {
		return slices.ContainsFunc(layers, func(layer FilterLayer) bool { return layer.Type == "video" && !layer.Disabled })
	}
	layers := func(layers []FilterLayer) error {
		for _, layer := range layers {
			if layer.Appearance == nil || (layer.Disabled && !includeDisabled) {
				continue
			}
			if includeDisabled && !layer.AppearanceEligible() {
				return errors.New("geometry and privacy layers cannot have appearance rules")
			}
			if err := visit(layer.Appearance, layer.Type == "video", layer.Disabled); err != nil {
				return err
			}
		}
		return nil
	}
	if f.Appearance != nil {
		// Scheduled layers share the template gate. Director scenes have
		// their own activation, playback and arbitration scope.
		video := hasVideo(f.Layers) || slices.ContainsFunc(f.Scenes, func(scene FilterScene) bool {
			return hasVideo(scene.Layers)
		})
		if err := visit(f.Appearance, video, false); err != nil {
			return err
		}
	}
	if err := layers(f.Layers); err != nil {
		return err
	}
	for _, scene := range f.Scenes {
		if err := layers(scene.Layers); err != nil {
			return err
		}
	}
	for _, scene := range f.DirectorScenes {
		if scene.Appearance != nil {
			if err := visit(scene.Appearance, hasVideo(scene.Layers), false); err != nil {
				return err
			}
		}
		if err := layers(scene.Layers); err != nil {
			return err
		}
	}
	return nil
}
