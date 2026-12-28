package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

type filterPreviewRequest struct {
	Source string        `json:"source"`
	Filter config.Filter `json:"filter"`
}

func (s *Server) draftFilterPreview(w http.ResponseWriter, r *http.Request) {
	if app.Lite || app.LiteWeb {
		fail(w, http.StatusForbidden, "草稿滤镜预览需要 Standard 版")
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || err != nil || kind != "application/json" || !sameOrigin(r) {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 草稿预览")
		return
	}
	if s.gateway == nil {
		fail(w, http.StatusConflict, "请随网关启动工作台")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	var input filterPreviewRequest
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Source == "" {
		fail(w, http.StatusBadRequest, "请检查草稿预览来源和滤镜参数")
		return
	}
	sub, err := s.gateway.PreviewWithFilter(r.Context(), input.Source, input.Filter)
	if err != nil {
		switch {
		case errors.Is(err, app.ErrPreviewCapacity):
			w.Header().Set("Retry-After", "5")
			fail(w, http.StatusTooManyRequests, "编码名额已满或 CPU 负载过高，请稍后再预览草稿")
		case errors.Is(err, app.ErrPreviewBusy):
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusTooManyRequests, "已有草稿预览正在运行，请先停止后重试")
		case errors.Is(err, app.ErrPreviewFilterInvalid):
			fail(w, http.StatusUnprocessableEntity, "滤镜草稿无效，请检查图层、编码器和参数")
		case errors.Is(err, app.ErrPreviewSourceUnavailable):
			fail(w, http.StatusConflict, "视频源已移除或正在关闭")
		default:
			fail(w, http.StatusServiceUnavailable, "草稿预览暂不可用")
		}
		return
	}
	switch r.URL.Query().Get("format") {
	case "":
		streamPreview(w, r, sub)
	case "mjpeg":
		s.streamPreviewMJPEG(w, r, sub)
	default:
		sub.Stop()
		fail(w, http.StatusBadRequest, "不支持的预览格式")
	}
}
