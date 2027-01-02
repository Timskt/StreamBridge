package editor

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"streambridge/internal/app"
)

func (s *Server) gbPlayback(w http.ResponseWriter, r *http.Request) {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || contentType != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 点播操作")
		return
	}
	var command app.GBPlaybackCommand
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查点播操作字段和请求大小")
		return
	}
	targets, err := s.gateway.SetGBPlayback(command)
	switch err {
	case nil:
		respond(w, http.StatusOK, map[string]any{"source": command.Source, "targets": targets})
	case app.ErrGBPlaybackUnavailable:
		fail(w, http.StatusConflict, "请随网关启动工作台并等待服务就绪")
	case app.ErrGBPlaybackRevision:
		fail(w, http.StatusConflict, "点播策略已变化，请刷新状态后重新选择")
	case app.ErrGBPlaybackTarget:
		fail(w, http.StatusUnprocessableEntity, "视频源或目标不存在，或同一设备有重复目标 ID")
	default:
		fail(w, http.StatusUnprocessableEntity, "请检查点播操作，选择同一来源的 1 至 64 个不同目标并提交各自的当前版本")
	}
}
