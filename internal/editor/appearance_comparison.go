package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

// A comparison only sees the authored template and explicitly supplied samples.
type appearanceComparison struct {
	Filter        config.Filter                           `json:"filter"`
	At            time.Time                               `json:"at"`
	Variables     map[string]json.RawMessage              `json:"variables,omitempty"`
	ManualRules   []string                                `json:"manual_rules,omitempty"`
	Events        []string                                `json:"events,omitempty"`
	FirstFrame    bool                                    `json:"first_frame,omitempty"`
	PlaybackEnded string                                  `json:"playback_ended,omitempty"`
	LiveDuration  map[string]appearanceLiveDurationSample `json:"live_duration,omitempty"`
	History       []appearanceComparisonPoint             `json:"history,omitempty"`
}

type appearanceComparisonRequest struct {
	appearanceComparison
	At      string                             `json:"at"`
	History []appearanceComparisonPointRequest `json:"history"`
}

type appearanceComparisonPointRequest struct {
	appearanceComparisonPoint
	At string `json:"at"`
}

func comparisonTime(value string) (time.Time, error) {
	at, ok := config.ParseAppearanceStart(value)
	if ok {
		return at, nil
	}
	if value != "" {
		if _, err := time.Parse(time.RFC3339, value); err != nil {
			return time.Time{}, err
		}
	}
	return time.Time{}, errAppearanceComparison
}

func (request appearanceComparisonRequest) sample() (appearanceComparison, error) {
	sample := request.appearanceComparison
	var err error
	sample.At, err = comparisonTime(request.At)
	if err != nil {
		return sample, err
	}
	for _, raw := range request.History {
		point := raw.appearanceComparisonPoint
		point.At, err = comparisonTime(raw.At)
		if err != nil {
			return sample, err
		}
		sample.History = append(sample.History, point)
	}
	return sample, nil
}

type comparedAppearance struct {
	ID        string    `json:"id"`
	Matched   bool      `json:"matched"`
	State     string    `json:"state"`
	BlockedBy string    `json:"blocked_by,omitempty"`
	Next      time.Time `json:"next,omitzero"`
	Reason    string    `json:"reason,omitempty"`
	ActiveAt  time.Time `json:"active_at,omitzero"`
	Until     time.Time `json:"until,omitzero"`
	Cooldown  time.Time `json:"cooldown_until,omitzero"`
}

type comparedScene struct {
	ID       string    `json:"id"`
	Priority int       `json:"priority"`
	State    string    `json:"state"`
	Trigger  string    `json:"trigger,omitempty"`
	Fault    string    `json:"fault,omitempty"`
	ReadyAt  time.Time `json:"ready_at,omitzero"`
}

type appearanceComparisonResult struct {
	EvaluatedAt time.Time            `json:"evaluated_at"`
	Rules       []comparedAppearance `json:"rules"`
	Scenes      []comparedScene      `json:"scenes"`
	Winner      string               `json:"winner,omitempty"`
	Restore     string               `json:"restore_scene,omitempty"`
	Applied     int                  `json:"applied_samples,omitempty"`
}

func (s *Server) compareAppearances(w http.ResponseWriter, r *http.Request) {
	if app.Lite {
		fail(w, http.StatusConflict, "出现规则需要标准版网关")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || mediaType != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 调度比较")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	var request appearanceComparisonRequest
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查调度比较字段和请求大小")
		return
	}
	if len(request.History) > maxAppearanceComparisonPoints {
		fail(w, http.StatusUnprocessableEntity, "历史与模拟故障最多可添加 24 个样本")
		return
	}
	sample, err := request.sample()
	if err != nil {
		code := http.StatusUnprocessableEntity
		if err != errAppearanceComparison {
			code = http.StatusBadRequest
		}
		fail(w, code, "请检查模拟和样本时间是否含有效日期、秒与时区，最多使用九位小数")
		return
	}
	result, err := sample.compare()
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "请检查模板、带时区的时间和样本是否匹配规则")
		return
	}
	respond(w, http.StatusOK, result)
}

var errAppearanceComparison = errors.New("invalid appearance comparison sample")

func (sample appearanceComparison) compare() (appearanceComparisonResult, error) {
	at := sample.At.UTC()
	if at.Year() < 1970 || at.Year() > 9997 {
		return appearanceComparisonResult{}, errAppearanceComparison
	}
	filter, err := config.CompileFilter(sample.Filter)
	if err != nil {
		return appearanceComparisonResult{}, err
	}
	rules := sample.Filter.AppearanceByID()
	plans, err := sample.compileRules(rules)
	if err != nil {
		return appearanceComparisonResult{}, err
	}
	history, err := sample.compileHistory(plans, at)
	if err != nil {
		return appearanceComparisonResult{}, err
	}
	byID := make(map[string]comparedAppearance, len(plans))
	for id, plan := range plans {
		byID[id] = sample.ruleAt(plan, at, history)
	}
	available := make(map[string]bool, len(rules))
	baseAndScheduled := filter.At(at).Layers
	for _, layer := range baseAndScheduled {
		if layer.Appearance != nil {
			available[layer.Appearance.ID] = true
		}
	}
	applyGate := func(layers []config.FilterLayer) {
		for _, layer := range layers {
			if layer.Disabled || layer.Appearance == nil {
				continue
			}
			id := layer.Appearance.ID
			result := byID[id]
			if result.State != "candidate" {
				continue
			}
			if !available[id] {
				result.State = "layer_window_closed"
			} else if gate := sample.Filter.Appearance; gate != nil && byID[gate.ID].State != "candidate" {
				result.State, result.BlockedBy = "template_gated", gate.ID
			}
			byID[id] = result
		}
	}
	applyGate(sample.Filter.Layers)
	for _, scene := range sample.Filter.Scenes {
		applyGate(scene.Layers)
	}
	result := appearanceComparisonResult{EvaluatedAt: at, Scenes: []comparedScene{}, Rules: make([]comparedAppearance, 0, len(plans)), Applied: history.applied}
	if err := sample.compareScenes(at, byID, history, &result); err != nil {
		return appearanceComparisonResult{}, err
	}
	sample.markFullFrameCoverage(baseAndScheduled, byID, result)
	for _, rule := range byID {
		result.Rules = append(result.Rules, rule)
	}
	slices.SortFunc(result.Rules, func(a, b comparedAppearance) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

func (sample appearanceComparison) compileRules(rules map[string]*config.AppearanceRule) (map[string]*config.AppearancePlan, error) {
	if len(rules) == 0 || len(sample.ManualRules) > len(rules) || len(sample.Events) > len(rules) {
		return nil, errAppearanceComparison
	}
	plans := make(map[string]*config.AppearancePlan, len(rules))
	keys, events := map[string]bool{}, map[string]bool{}
	for id, rule := range rules {
		plan, err := config.CompileAppearance(*rule)
		if err != nil {
			return nil, err
		}
		plans[id] = plan
		for _, key := range plan.VariableKeys() {
			keys[key] = true
		}
		if rule.Event != "" {
			events[rule.Event] = true
		}
	}
	for key, raw := range sample.Variables {
		if !keys[key] || len(raw) > 4096 {
			return nil, errAppearanceComparison
		}
	}
	for _, id := range sample.ManualRules {
		if rule := rules[id]; rule == nil || rule.Mode != "manual" {
			return nil, errAppearanceComparison
		}
	}
	for _, name := range sample.Events {
		if !events[name] {
			return nil, errAppearanceComparison
		}
	}
	if sample.PlaybackEnded != "" {
		if rule := rules[sample.PlaybackEnded]; rule == nil || rule.Playback != "once" {
			return nil, errAppearanceComparison
		}
	}
	for id, live := range sample.LiveDuration {
		if plan := plans[id]; plan == nil || plan.LiveDuration == nil || !validAppearanceLiveSample(live) {
			return nil, errAppearanceComparison
		}
	}
	return plans, nil
}

func (sample appearanceComparison) ruleAt(plan *config.AppearancePlan, at time.Time, history comparisonHistory) comparedAppearance {
	rule := plan.Rule
	result := comparedAppearance{ID: rule.ID, State: "waiting", Next: plan.Next(at)}
	prior := history.rules[rule.ID]
	if prior.paused {
		return comparedAppearance{ID: rule.ID, State: "paused"}
	}
	if sample.PlaybackEnded == rule.ID || prior.endedReason == "playback_ended" && prior.endedAt.Equal(at) {
		result.State = "playback_finished"
		return result
	}
	if plan.Calendar != nil && !plan.Calendar.ActiveAt(at) {
		result.State = "outside_window"
		return result
	}
	switch rule.Mode {
	case "always", "calendar":
		result.Matched = true
	case "manual":
		result.Matched = slices.Contains(sample.ManualRules, rule.ID) || prior.signalAt.Equal(at)
	case "once", "interval", "random":
		result.Matched = plan.Next(at.Add(-time.Nanosecond)).Equal(at)
	case "variable":
		result.Matched = plan.MatchesVariables(func(key string) []byte { return sample.Variables[key] })
	case "event":
		result.Matched = slices.Contains(sample.Events, rule.Event) || prior.signalAt.Equal(at)
	case "live_start":
		result.Matched = sample.FirstFrame
	case "after_playback":
		result.Matched = history.endedPlayback(rule.AfterRule, sample.PlaybackEnded, at)
	case "live_duration":
		live := previewLiveDuration(*plan.LiveDuration, sample.LiveDuration[rule.ID])
		result.Matched = live.State == "ready" || live.State == "active_playback"
		if !result.Matched {
			result.State = live.State
		}
	}
	if result.Matched {
		result.State = "candidate"
		if rule.DebounceMS > 0 {
			result.State = "debounce"
		}
	}
	return prior.evaluate(plan, at, result)
}

func (sample appearanceComparison) compareScenes(at time.Time, byID map[string]comparedAppearance, history comparisonHistory, result *appearanceComparisonResult) error {
	director := automation.NewDefaultDirector()
	type candidate struct {
		action automation.DirectorAction
		at     time.Time
	}
	var candidates []candidate
	for _, scene := range sample.Filter.DirectorScenes {
		item := comparedScene{ID: scene.ID, Priority: scene.Priority, State: "waiting"}
		var activated time.Time
		include := func(rule *config.AppearanceRule) {
			if rule == nil || byID[rule.ID].State != "candidate" {
				return
			}
			start := byID[rule.ID].ActiveAt
			if start.IsZero() {
				start = at
			}
			if activated.IsZero() || start.Before(activated) {
				activated = start
			}
		}
		if scene.Appearance != nil {
			include(scene.Appearance)
		} else {
			for _, layer := range scene.Layers {
				if !layer.Disabled {
					include(layer.Appearance)
				}
			}
		}
		actionID := "appearance." + scene.ID
		if fault := history.faults[scene.ID]; fault.reason != "" && (activated.IsZero() || !activated.Before(fault.since)) {
			item.Trigger, item.Fault = "fault", fault.reason
			activated = time.Time{}
			switch {
			case at.Before(fault.cooldown):
				item.State, item.ReadyAt = "fault_cooldown", fault.cooldown
			case at.Before(fault.ready):
				item.State, item.ReadyAt = "fault_debounce", fault.ready
			default:
				activated, actionID = fault.ready, "fault-"+scene.ID
			}
		}
		if !activated.IsZero() {
			item.State = "scene_suppressed"
			candidates = append(candidates, candidate{automation.DirectorAction{ID: actionID, SceneID: scene.ID,
				Mode: automation.DirectorFault, Priority: scene.Priority}, activated})
		}
		result.Scenes = append(result.Scenes, item)
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return a.at.Compare(b.at) })
	for _, item := range candidates {
		if _, err := director.Trigger(item.action, item.at); err != nil {
			return err
		}
	}
	current := director.Snapshot(at)
	if winner := current.Scene; winner != nil {
		result.Winner = winner.SceneID
		result.Restore = current.RestoreSceneID
	}
	for index, scene := range sample.Filter.DirectorScenes {
		if scene.ID == result.Winner {
			result.Scenes[index].State = "selected"
			continue
		}
		block := func(rule *config.AppearanceRule, state, blockedBy string) {
			if rule == nil || byID[rule.ID].State != "candidate" {
				return
			}
			value := byID[rule.ID]
			value.State, value.BlockedBy = state, blockedBy
			byID[rule.ID] = value
		}
		state, blockedBy := "scene_not_triggered", scene.ID
		if result.Scenes[index].State == "scene_suppressed" {
			state, blockedBy = "scene_suppressed", result.Winner
		}
		block(scene.Appearance, state, blockedBy)
		for _, layer := range scene.Layers {
			if !layer.Disabled {
				block(layer.Appearance, state, blockedBy)
			}
		}
	}
	return nil
}

// effectiveSpec paints baseline, selected director and scheduled layers in
// that order. Only full-frame media guarantee occlusion without source pixels.
func (sample appearanceComparison) markFullFrameCoverage(baseAndScheduled []config.FilterLayer, byID map[string]comparedAppearance, result appearanceComparisonResult) {
	var behind []string
	paint := func(layers []config.FilterLayer, onlyOwn bool, sceneID string) {
		for _, layer := range layers {
			if layer.Disabled || onlyOwn && layer.Appearance == nil {
				continue
			}
			if layer.Appearance != nil && byID[layer.Appearance.ID].State != "candidate" {
				continue
			}
			if layer.FullFrame && (layer.Type == "image" || layer.Type == "video") {
				blocking := sceneID
				if layer.Appearance != nil {
					blocking = layer.Appearance.ID
				}
				for _, id := range behind {
					value := byID[id]
					value.State, value.BlockedBy = "covered_by_full_frame", blocking
					byID[id] = value
				}
				behind = behind[:0]
			}
			if layer.Appearance == nil {
				continue
			}
			switch layer.Type {
			case "text", "clock", "image", "video", "box", "widget":
				behind = append(behind, layer.Appearance.ID)
			}
		}
	}
	gate := sample.Filter.Appearance
	open := gate == nil || byID[gate.ID].State == "candidate"
	if open {
		paint(sample.Filter.Layers, false, "")
	}
	for index, scene := range sample.Filter.DirectorScenes {
		if scene.ID == result.Winner {
			paint(scene.Layers, scene.Appearance == nil && result.Scenes[index].Trigger != "fault", scene.ID)
			break
		}
	}
	if open {
		paint(baseAndScheduled[len(sample.Filter.Layers):], false, "")
	}
}
