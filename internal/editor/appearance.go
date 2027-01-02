package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

type appearanceSimulation struct {
	Rule         config.AppearanceRule         `json:"rule"`
	Video        bool                          `json:"video,omitempty"`
	At           *time.Time                    `json:"at,omitempty"`
	Variable     json.RawMessage               `json:"variable,omitempty"`
	Variables    map[string]json.RawMessage    `json:"variables,omitempty"`
	LiveDuration *appearanceLiveDurationSample `json:"live_duration,omitempty"`
	Signal       string                        `json:"signal,omitempty"`
}

type appearanceLiveDurationSample struct {
	ElapsedSeconds int  `json:"elapsed_seconds"`
	Runs           int  `json:"runs"`
	Active         bool `json:"active"`
}

type appearanceLiveDurationPreview struct {
	ThresholdSeconds int    `json:"threshold_seconds,omitempty"`
	RemainingSeconds *int   `json:"remaining_seconds,omitempty"`
	State            string `json:"state"`
}

type appearancePreview struct {
	EvaluatedAt  time.Time                      `json:"evaluated_at"`
	InWindow     bool                           `json:"in_window"`
	WindowStart  time.Time                      `json:"window_start,omitzero"`
	WindowEnd    time.Time                      `json:"window_end,omitzero"`
	Matches      *bool                          `json:"matches,omitempty"`
	Next         []time.Time                    `json:"next"`
	LiveDuration *appearanceLiveDurationPreview `json:"live_duration,omitempty"`
}

func (s *Server) appearance(w http.ResponseWriter, r *http.Request) {
	if app.Lite {
		fail(w, http.StatusConflict, "出现规则需要标准版网关")
		return
	}
	if r.URL.Path == "/api/appearance" && r.Method == http.MethodGet {
		if s.gateway == nil {
			fail(w, http.StatusConflict, "请随网关启动工作台")
			return
		}
		source, branch := r.URL.Query().Get("source"), r.URL.Query().Get("filter")
		if !app.ValidAppearanceBranch(source, branch) {
			fail(w, http.StatusUnprocessableEntity, "请检查视频源和模板 ID")
			return
		}
		current, err := s.gateway.AppearanceStatus(source, branch)
		if err != nil {
			directorError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]any{"current": current, "sampled_at": time.Now()})
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || mediaType != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 出现规则命令")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if r.URL.Path == "/api/appearance/simulate" {
		var request appearanceSimulation
		if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
			fail(w, http.StatusBadRequest, "请检查模拟字段和请求大小")
			return
		}
		simulateAppearance(w, request)
		return
	}
	if s.gateway == nil {
		fail(w, http.StatusConflict, "请随网关启动工作台")
		return
	}
	var command app.AppearanceCommand
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查操作字段和请求大小")
		return
	}
	current, err := s.gateway.Appearance(command)
	if err != nil {
		if errors.Is(err, app.ErrAppearancePaused) {
			fail(w, http.StatusConflict, "规则已暂停，请先恢复调度")
			return
		}
		if errors.Is(err, app.ErrAppearanceSkipUnavailable) {
			fail(w, http.StatusConflict, "规则没有可以跳过的下一次触发")
			return
		}
		if errors.Is(err, app.ErrAppearanceOutsideWindow) {
			fail(w, http.StatusConflict, "当前时间在规则允许的日历时段之外")
			return
		}
		if errors.Is(err, app.ErrSceneCommand) {
			fail(w, http.StatusUnprocessableEntity, "请检查规则、事件名称或允许的操作")
			return
		}
		directorError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]any{"current": current, "sampled_at": time.Now()})
}

func simulateAppearance(w http.ResponseWriter, request appearanceSimulation) {
	hasSample := request.Variable != nil || request.Variables != nil
	if hasSample && request.Rule.Mode != "variable" || config.ValidateAppearance(request.Rule, request.Video) != nil {
		fail(w, http.StatusUnprocessableEntity, "请检查规则时限、触发条件和播放方式")
		return
	}
	plan, err := config.CompileAppearance(request.Rule)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "出现规则无效")
		return
	}
	at := time.Now().UTC()
	if request.At != nil {
		at = request.At.UTC()
		if at.Year() < 1970 || at.Year() > 9997 {
			fail(w, http.StatusUnprocessableEntity, "模拟时间必须在 1970 至 9997 年之间")
			return
		}
	}
	result := appearancePreview{EvaluatedAt: at, InWindow: true, Next: []time.Time{}}
	if request.Rule.Mode == "live_start" || request.Rule.Mode == "after_playback" || request.Signal != "" {
		if request.At != nil || request.LiveDuration != nil {
			fail(w, http.StatusUnprocessableEntity, "事件模拟只需选择触发信号")
			return
		}
		switch request.Rule.Mode {
		case "live_start":
			if request.Signal == "first_frame" || request.Signal == "no_live_output" {
				result.Matches = new(request.Signal == "first_frame")
			}
		case "after_playback":
			switch request.Signal {
			case "playback_ended", "cancelled", "startup_timeout", "duration_elapsed":
				result.Matches = new(request.Signal == "playback_ended")
			}
		}
		if result.Matches == nil {
			fail(w, http.StatusUnprocessableEntity, "请选择与触发方式匹配的信号")
			return
		}
		respond(w, http.StatusOK, result)
		return
	}
	if plan.LiveDuration != nil {
		var sample appearanceLiveDurationSample
		if request.LiveDuration != nil {
			sample = *request.LiveDuration
		}
		if request.At != nil || !validAppearanceLiveSample(sample) {
			fail(w, http.StatusUnprocessableEntity, "请检查有效直播时长、已触发次数和播放状态")
			return
		}
		result.LiveDuration = previewLiveDuration(*plan.LiveDuration, sample)
		respond(w, http.StatusOK, result)
		return
	}
	if request.LiveDuration != nil {
		fail(w, http.StatusUnprocessableEntity, "有效直播时长样本仅适用于按直播时长触发")
		return
	}
	if plan.Calendar != nil {
		result.WindowStart, result.WindowEnd = plan.Calendar.Window(at)
		result.InWindow = !result.WindowStart.IsZero() && !result.WindowStart.After(at)
	}
	if request.Rule.Mode == "variable" {
		if request.Variable != nil {
			if request.Variables != nil || plan.Rule.Variable.Key == "" {
				fail(w, http.StatusUnprocessableEntity, "组合条件请按变量引用分别填写模拟值")
				return
			}
			request.Variables = map[string]json.RawMessage{plan.Rule.Variable.Key: request.Variable}
		}
		for key, raw := range request.Variables {
			if len(raw) > 4096 || !slices.Contains(plan.VariableKeys(), key) {
				fail(w, http.StatusUnprocessableEntity, "请仅填写规则引用的变量，每个模拟值上限为 4096 字节")
				return
			}
		}
		result.Matches = new(result.InWindow && plan.MatchesVariables(func(key string) []byte {
			return request.Variables[key]
		}))
	}
	for next := plan.Next(at); len(result.Next) < 6 && !next.IsZero() && next.Year() <= 9999; next = plan.Next(next) {
		result.Next = append(result.Next, next)
	}
	respond(w, http.StatusOK, result)
}

func validAppearanceLiveSample(sample appearanceLiveDurationSample) bool {
	return sample.ElapsedSeconds >= 0 && sample.ElapsedSeconds <= config.AppearanceLiveMaxSeconds &&
		sample.Runs >= 0 && sample.Runs <= 1_000_000 && (!sample.Active || sample.Runs != 0)
}

func previewLiveDuration(rule config.AppearanceLiveDuration, sample appearanceLiveDurationSample) *appearanceLiveDurationPreview {
	threshold := rule.ThresholdSeconds(sample.Runs)
	result := &appearanceLiveDurationPreview{ThresholdSeconds: threshold, State: "waiting"}
	switch {
	case sample.Active && (threshold == 0 || rule.Repeat == "after_finish"):
		result.State = "active_playback"
	case threshold == 0:
		result.State = "max_runs"
	default:
		remaining := max(0, threshold-sample.ElapsedSeconds)
		result.RemainingSeconds = &remaining
		if sample.Active {
			result.State = "active_playback"
		} else if remaining == 0 {
			result.State = "ready"
		}
	}
	return result
}
