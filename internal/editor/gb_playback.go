package editor

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"streambridge/internal/app"
	"streambridge/internal/status"
)

// Only use the server's playback row. The caller selects one entry from the
// same bounded history it can read via /api/status, never a socket address.
func (s *Server) gbPlaybackTCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(w, http.StatusMethodNotAllowed, "请使用 GET 读取连接状态")
		return
	}
	const invalid = "请提供点播编号和开始时间"
	if len(r.URL.RawQuery) > 128 {
		fail(w, http.StatusBadRequest, invalid)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	id, idErr := strconv.ParseUint(query.Get("playback_id"), 10, 64)
	start, timeErr := strconv.ParseInt(query.Get("started_unix_ms"), 10, 64)
	if err != nil || len(query) != 2 || len(query["playback_id"]) != 1 || len(query["started_unix_ms"]) != 1 ||
		idErr != nil || id == 0 || timeErr != nil || start <= 0 {
		fail(w, http.StatusBadRequest, invalid)
		return
	}
	if s.gateway == nil || s.snapshot == nil {
		fail(w, http.StatusConflict, "请随网关启动工作台并等待服务就绪")
		return
	}
	rows := s.snapshot().Playbacks
	for i := range rows {
		if rows[i].ID == id && rows[i].StartedUnixMS == start {
			respond(w, http.StatusOK, s.gateway.SamplePlaybackTCP(&rows[i]))
			return
		}
	}
	respond(w, http.StatusOK, status.TCPObservation{PlaybackID: id, StartedUnixMS: start, State: "inactive"})
}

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
