package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func (s *Server) director(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 场景命令")
		return
	}
	if s.gateway == nil || app.Lite {
		fail(w, http.StatusConflict, "场景导演需要运行中的标准版网关")
		return
	}
	var input struct {
		app.DirectorCommand
		Revision string `json:"revision,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查场景命令字段和请求大小")
		return
	}
	command := input.DirectorCommand
	var expected *config.Config
	if command.Action == "motion_start" || command.Action == "trigger" && input.Revision != "" {
		var err error
		expected, err = s.readAppliedRevision(input.Revision)
		if err != nil {
			if command.Action == "motion_start" {
				directorError(w, app.ErrOutputMotionConfig)
			} else {
				directorError(w, app.ErrSceneRevision)
			}
			return
		}
	}
	status, err := s.gateway.DirectEditorScene(command, expected)
	if err != nil {
		directorError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]any{
		"source": command.Source, "filter": command.Filter,
		"configured": status.Configured, "current": status,
	})
}

var errConfigRevision = errors.New("invalid configuration revision")

func (s *Server) readAppliedRevision(revision string) (*config.Config, error) {
	if len(revision) != 64 {
		return nil, errConfigRevision
	}
	info, err := os.Lstat(s.path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigTemplateBytes {
		return nil, errConfigRevision
	}
	file, err := os.Open(s.path)
	if err != nil {
		return nil, errConfigRevision
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxConfigTemplateBytes+1))
	if err != nil || len(raw) > maxConfigTemplateBytes || s.revision(raw) != revision {
		return nil, errConfigRevision
	}
	expected, err := config.Parse(raw)
	if err != nil {
		return nil, errConfigRevision
	}
	return expected, nil
}

func directorError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, automation.ErrDirectorAction), errors.Is(err, automation.ErrDirectorDuration), errors.Is(err, app.ErrSceneCommand):
		fail(w, http.StatusUnprocessableEntity, "请检查场景 ID、触发模式、时限和有效配置")
	case errors.Is(err, automation.ErrDirectorCooldown):
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "场景仍在冷却期，请等待后重试")
	case errors.Is(err, automation.ErrDirectorLimit), errors.Is(err, automation.ErrDirectorOverlayLimit):
		fail(w, http.StatusTooManyRequests, "场景运行数量已达到资源上限")
	case errors.Is(err, automation.ErrDirectorConflict), errors.Is(err, app.ErrSceneConflict):
		fail(w, http.StatusConflict, "场景 ID 已绑定到不同的活动，请先取消旧活动")
	case errors.Is(err, app.ErrOutputMotionBinding):
		fail(w, http.StatusConflict, "运镜需要启用且独占滤镜模板的输出。请核对绑定、启用状态与已应用配置。")
	case errors.Is(err, app.ErrOutputMotionConfig):
		respond(w, http.StatusConflict, map[string]string{"code": "scene_config_conflict", "error": "运镜配置已变更或尚未应用。请重新读取配置并核对输出后重试。"})
	case errors.Is(err, app.ErrSceneRevision):
		respond(w, http.StatusConflict, map[string]string{"code": "scene_config_conflict", "error": "配置已变更或尚未应用。请重新加载并核对视角与输出。"})
	case errors.Is(err, automation.ErrDirectorNotActive):
		fail(w, http.StatusConflict, "无法续期已结束的场景活动")
	case errors.Is(err, app.ErrSceneUnavailable):
		fail(w, http.StatusConflict, "摄像机或处理分支当前不可用")
	default:
		fail(w, http.StatusConflict, "场景命令未能应用")
	}
}
