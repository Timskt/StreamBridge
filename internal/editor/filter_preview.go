package editor

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/media"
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
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Source == "" || input.Source != r.URL.Query().Get("source") {
		fail(w, http.StatusBadRequest, "请检查草稿预览来源和滤镜参数")
		return
	}
	s.serveDraftPreview(w, r, &input.Filter)
}

// A comparison joins two requests under one credential and one comparison
// identifier. The shared input also checks the physical source generation.
func (s *Server) serveDraftPreview(w http.ResponseWriter, r *http.Request, draft *config.Filter) {
	q := r.URL.Query()
	id := q.Get("compare_id")
	if q.Get("source") == "" || len(q["source"]) != 1 || !validCompareID(id) || len(q["compare_id"]) > 1 || draft == nil && id == "" {
		fail(w, http.StatusBadRequest, "请检查草稿对照来源与标识")
		return
	}
	if format := q.Get("format"); format != "" && format != "mjpeg" {
		fail(w, http.StatusBadRequest, "不支持的预览格式")
		return
	}
	var pair [sha256.Size]byte
	if id != "" {
		pair = sha256.Sum256([]byte(r.Header.Get("Authorization") + "\x00" + id))
	}
	var sub media.Subscriber
	var err error
	if draft == nil {
		sub, err = s.gateway.PreviewDraftOriginal(r.Context(), q.Get("source"), pair)
	} else {
		sub, err = s.gateway.PreviewDraftFilter(r.Context(), q.Get("source"), *draft, pair)
	}
	if err != nil {
		switch {
		case errors.Is(err, app.ErrPreviewUnsupported):
			fail(w, http.StatusForbidden, "草稿滤镜预览需要 Standard 版")
		case errors.Is(err, app.ErrPreviewCapacity):
			w.Header().Set("Retry-After", "5")
			fail(w, http.StatusTooManyRequests, "播放或编码名额已满，或 CPU 负载过高，请稍后再预览草稿")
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
	if q.Get("format") == "mjpeg" {
		s.streamPreviewMJPEG(w, r, sub)
	} else {
		streamPreview(w, r, sub)
	}
}
