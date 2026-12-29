package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

type appearanceSimulation struct {
	Rule     config.AppearanceRule `json:"rule"`
	Video    bool                  `json:"video,omitempty"`
	At       *time.Time            `json:"at,omitempty"`
	Variable json.RawMessage       `json:"variable,omitempty"`
}

type appearancePreview struct {
	EvaluatedAt time.Time   `json:"evaluated_at"`
	InWindow    bool        `json:"in_window"`
	WindowStart time.Time   `json:"window_start,omitzero"`
	WindowEnd   time.Time   `json:"window_end,omitzero"`
	Matches     *bool       `json:"matches,omitempty"`
	Next        []time.Time `json:"next"`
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
		respond(w, http.StatusOK, map[string]any{"current": current})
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
	respond(w, http.StatusOK, map[string]any{"current": current})
}

func simulateAppearance(w http.ResponseWriter, request appearanceSimulation) {
	if len(request.Variable) > 4096 || len(request.Variable) > 0 && request.Rule.Mode != "variable" || config.ValidateAppearance(request.Rule, request.Video) != nil {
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
	if plan.Calendar != nil {
		result.WindowStart, result.WindowEnd = plan.Calendar.Window(at)
		result.InWindow = !result.WindowStart.IsZero() && !result.WindowStart.After(at)
	}
	if request.Rule.Mode == "variable" {
		result.Matches = new(result.InWindow && plan.MatchesVariable(request.Variable))
	}
	for next := plan.Next(at); len(result.Next) < 6 && !next.IsZero() && next.Year() <= 9999; next = plan.Next(next) {
		result.Next = append(result.Next, next)
	}
	respond(w, http.StatusOK, result)
}
