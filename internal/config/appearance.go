package config

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// AppearanceRule configures a visual layer, a template's optional effects or
// a director scene. IDs are stable across edits and unique within a template.
type AppearanceRule struct {
	ID                 string                  `yaml:"id" json:"id"`
	Mode               string                  `yaml:"mode" json:"mode"`
	LiveDuration       *AppearanceLiveDuration `yaml:"live_duration,omitempty" json:"live_duration,omitempty"`
	AfterRule          string                  `yaml:"after_rule,omitempty" json:"after_rule,omitempty"`
	StartAt            string                  `yaml:"start_at,omitempty" json:"start_at,omitempty"`
	Calendar           *Schedule               `yaml:"calendar,omitempty" json:"calendar,omitempty"`
	IntervalSeconds    int                     `yaml:"interval_seconds,omitempty" json:"interval_seconds,omitempty"`
	MinIntervalSeconds int                     `yaml:"min_interval_seconds,omitempty" json:"min_interval_seconds,omitempty"`
	MaxIntervalSeconds int                     `yaml:"max_interval_seconds,omitempty" json:"max_interval_seconds,omitempty"`
	Variable           *AppearanceCondition    `yaml:"variable,omitempty" json:"variable,omitempty"`
	Event              string                  `yaml:"event,omitempty" json:"event,omitempty"`
	DurationSeconds    int                     `yaml:"duration_seconds,omitempty" json:"duration_seconds,omitempty"`
	Playback           string                  `yaml:"playback,omitempty" json:"playback,omitempty"`
	Repeat             string                  `yaml:"repeat,omitempty" json:"repeat,omitempty"`
	CooldownMS         int                     `yaml:"cooldown_ms,omitempty" json:"cooldown_ms,omitempty"`
	DebounceMS         int                     `yaml:"debounce_ms,omitempty" json:"debounce_ms,omitempty"`
	PersistHistory     bool                    `yaml:"persist_history,omitempty" json:"persist_history,omitempty"`
}

const (
	AppearanceLiveMaxSeconds = 7 * 24 * 60 * 60
	AppearanceLiveMaxRuns    = 10000
)

// Keep the first three paths stable for v1 rule history. The program
// sidecar is independently replaceable under the same process lock.
func AppearanceCheckpointPaths(configPath string) [5]string {
	path := configPath + ".streambridge-live-duration.json"
	return [5]string{path, path + ".lock", path + ".pending", path + ".programs", path + ".programs.pending"}
}

// AppearanceLiveDuration measures eligible output time. Repeat governs this
// clock independently of the other modes' retrigger policies.
type AppearanceLiveDuration struct {
	Output          *AppearanceOutput `yaml:"output,omitempty" json:"output,omitempty"`
	AfterSeconds    int               `yaml:"after_seconds" json:"after_seconds"`
	Repeat          string            `yaml:"repeat,omitempty" json:"repeat,omitempty"`
	IntervalSeconds int               `yaml:"interval_seconds,omitempty" json:"interval_seconds,omitempty"`
	MaxRuns         int               `yaml:"max_runs,omitempty" json:"max_runs,omitempty"`
	Continuity      string            `yaml:"continuity,omitempty" json:"continuity,omitempty"`
	Restart         string            `yaml:"restart,omitempty" json:"restart,omitempty"`
}

// AppearanceOutput identifies a writer on this branch, never a destination URL.
type AppearanceOutput struct {
	Protocol string `yaml:"protocol" json:"protocol"`
	ID       string `yaml:"id" json:"id"`
}

func (o *AppearanceOutput) clone() *AppearanceOutput {
	if o == nil {
		return nil
	}
	copy := *o
	return &copy
}

func (o *AppearanceOutput) valid() bool {
	switch o.Protocol {
	case "rtsp":
		return len(o.ID) > 1 && len(o.ID) <= 128 && o.ID[0] == '/' && validRTSPPath(o.ID[1:])
	case "gb28181", "rtsp_publish", "srt", "whip":
		return ValidAppearanceToken(o.ID, 128)
	default:
		return false
	}
}

type AppearancePlan struct {
	Rule         AppearanceRule
	Start        time.Time
	Calendar     *ScheduleMatcher
	LiveDuration *AppearanceLiveDuration
	condition    *appearancePredicate
	variableKeys []string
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
	case "once", "interval", "random", "event", "live_duration", "live_start", "after_playback":
		if rule.DurationSeconds == 0 && rule.Playback != "once" {
			return errors.New("point appearance requires duration_seconds or once video playback")
		}
	}
	return nil
}

// ParseAppearanceStart parses a timestamp with the exact precision allowed for
// appearance scheduling and simulation.
func ParseAppearanceStart(value string) (time.Time, bool) {
	return parseAppearanceStart(value)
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
	if (rule.Mode == "live_duration") != (rule.LiveDuration != nil) {
		return nil, errors.New("appearance live_duration must match the trigger mode")
	}
	if (rule.Mode == "after_playback") != (rule.AfterRule != "") {
		return nil, errors.New("appearance after_rule must match the after_playback trigger")
	}
	if rule.Mode != "once" && rule.Mode != "interval" && rule.Mode != "random" && !p.Start.IsZero() {
		return nil, errors.New("appearance start_at requires once, interval or random mode")
	}
	switch rule.Mode {
	case "always":
		if rule.PersistHistory {
			return nil, errors.New("always appearance has no scheduled history to persist")
		}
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
		condition, err := rule.Variable.Compile()
		if err != nil {
			return nil, err
		}
		p.Rule.Variable = condition.Rule.Variable
		p.condition, p.variableKeys = condition.condition, condition.variableKeys
	case "event":
		if !ValidAppearanceToken(rule.Event, 64) {
			return nil, errors.New("appearance event must be a token of 1-64 bytes")
		}
	case "live_start", "after_playback", "live_duration":
		if rule.Calendar != nil || rule.Repeat != "" || rule.CooldownMS != 0 || rule.DebounceMS != 0 {
			return nil, errors.New("live and playback triggers cannot have calendar, retrigger, cooldown or debounce modifiers")
		}
		if rule.Mode == "after_playback" && (!ValidAppearanceToken(rule.AfterRule, 48) || rule.ID == rule.AfterRule || rule.Playback != "") {
			return nil, errors.New("after_playback requires a different playback rule and cannot control playback")
		}
		if rule.Mode != "live_duration" {
			break
		}
		live, err := rule.LiveDuration.compile()
		if err != nil {
			return nil, err
		}
		authored := *rule.LiveDuration
		authored.Output = authored.Output.clone()
		p.Rule.LiveDuration = &authored
		p.LiveDuration = &live
	default:
		return nil, errors.New("unsupported appearance trigger mode")
	}
	return p, nil
}

func (live AppearanceLiveDuration) compile() (AppearanceLiveDuration, error) {
	if live.Output != nil {
		if !live.Output.valid() {
			return live, errors.New("live duration output requires a supported protocol and a stable output id or RTSP path")
		}
		live.Output = live.Output.clone()
	}
	if live.AfterSeconds < 1 || live.AfterSeconds > AppearanceLiveMaxSeconds || live.MaxRuns < 0 || live.MaxRuns > AppearanceLiveMaxRuns {
		return live, errors.New("live duration appearance requires 1-604800 seconds and at most 10000 runs")
	}
	if live.Repeat == "" {
		live.Repeat = "once"
	}
	switch live.Repeat {
	case "once":
		if live.MaxRuns > 1 {
			return live, errors.New("single live duration appearance allows at most one run")
		}
	case "interval", "after_finish":
		if live.IntervalSeconds < 1 || live.IntervalSeconds > AppearanceLiveMaxSeconds {
			return live, errors.New("repeating live duration appearance requires an interval of 1-604800 seconds")
		}
	default:
		return live, errors.New("live duration appearance repeat must be once, interval or after_finish")
	}
	if live.Repeat == "once" && live.IntervalSeconds != 0 {
		return live, errors.New("single live duration appearance does not have an interval")
	}
	if live.Continuity == "" {
		live.Continuity = "cumulative"
	}
	if live.Continuity != "cumulative" && live.Continuity != "continuous" {
		return live, errors.New("live duration appearance continuity must be cumulative or continuous")
	}
	if live.Restart == "" {
		live.Restart = "reset"
	}
	if live.Restart != "reset" && live.Restart != "resume" {
		return live, errors.New("live duration restart must be reset or resume")
	}
	if live.Restart == "resume" && live.Continuity != "cumulative" {
		return live, errors.New("live duration restart resume requires cumulative continuity")
	}
	return live, nil
}

// ThresholdSeconds returns the next target for the compiled clock. Zero
// indicates the rule has already reached its configured number of activations.
func (live AppearanceLiveDuration) ThresholdSeconds(runs int) int {
	if runs == 0 {
		return live.AfterSeconds
	}
	if live.Repeat == "once" || live.MaxRuns > 0 && runs >= live.MaxRuns {
		return 0
	}
	return live.IntervalSeconds
}

func ValidAppearanceToken(value string, maxBytes int) bool {
	return len(value) <= maxBytes && safeSIPToken.MatchString(value) && value != "." && value != ".."
}

// Target names can be reused across registrars. Only a name selected by a
// rule must be unambiguous on the exact branch whose frames advance it.
func (s Source) validateLiveTargets(filters map[string]Filter) error {
	type binding struct{ filter, channel, id string }
	seen := make(map[binding]bool)
	check := func(b binding) error {
		if !seen[b] {
			seen[b] = true
			return nil
		}
		for _, rule := range filters[b.filter].AppearanceByID() {
			if live := rule.LiveDuration; live != nil && live.Output != nil && live.Output.Protocol == "gb28181" && live.Output.ID == b.id {
				return fmt.Errorf("source %q filter %q has ambiguous GB28181 output %q for live duration", s.ID, b.filter, b.id)
			}
		}
		return nil
	}
	for _, target := range s.Targets {
		if err := check(binding{filter: target.Filter, id: target.ID}); err != nil {
			return err
		}
	}
	for _, ch := range s.VirtualChannels {
		for _, target := range ch.Targets {
			if err := check(binding{ch.Filter, ch.ID, target.ID}); err != nil {
				return err
			}
		}
		for _, target := range s.Targets {
			if slices.Contains(target.VirtualChannels, ch.ID) {
				if err := check(binding{ch.Filter, ch.ID, target.ID}); err != nil {
					return err
				}
			}
		}
	}
	return nil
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
	add := func(key string) {
		if keys == nil {
			keys = make(map[string]struct{})
		}
		keys[key] = struct{}{}
	}
	for _, f := range c.Filters {
		for _, key := range f.WidgetVariableKeys() {
			add(key)
		}
		for _, binding := range f.Enhancement.EnvironmentBindings() {
			add(binding.Variable)
		}
		_ = f.visitAppearances(func(rule *AppearanceRule, _, _ bool) error {
			rule.Variable.visitKeys(add)
			return nil
		}, false)
	}
	for _, source := range c.Sources {
		if source.Disabled || source.VirtualSource == nil {
			continue
		}
		for _, item := range source.VirtualSource.Playlist {
			if !item.Disabled {
				item.Condition.visitKeys(add)
			}
		}
	}
	return keys
}

// Geometry and privacy effects are never dropped by a template-wide gate.
// Changing geometry ahead of an existing mask could expose its subject.
func (l FilterLayer) AppearanceEligible() bool {
	switch l.Type {
	case "text", "clock", "image", "video", "box", "widget", "eq", "sharpen", "denoise", "dehaze":
		return true
	default:
		return false
	}
}

func (f Filter) validateAppearances() error {
	seen := make(map[string]struct{})
	var playback *AppearanceRule
	var followers []*AppearanceRule
	err := f.visitAppearances(func(rule *AppearanceRule, video, disabled bool) error {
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
			if playback != nil {
				return errors.New("choose a single appearance rule to control video playback")
			}
			playback = rule
		}
		if rule.Mode == "after_playback" && !disabled {
			followers = append(followers, rule)
		}
		return nil
	}, true)
	if err != nil {
		return err
	}
	for _, rule := range followers {
		if playback == nil || playback.ID != rule.AfterRule || playback.Playback != "once" {
			return fmt.Errorf("appearance %q requires an enabled playback: once rule %q in the same filter", rule.ID, rule.AfterRule)
		}
	}
	return nil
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
