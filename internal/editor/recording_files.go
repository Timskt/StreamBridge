package editor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/recording"
)

const (
	recordingFilesPath   = "/api/recording/files"
	recordingContentPath = "/api/recording/content"
	recordingReadTimeout = 2 * time.Minute
)

func recordingFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, recording.ErrRecordingUnavailable):
		fail(w, http.StatusNotFound, "该画面的录像目录当前不可用")
	case errors.Is(err, recording.ErrRecordingNotFound):
		fail(w, http.StatusNotFound, "录像已过期或文件不可用")
	case errors.Is(err, recording.ErrRecordingQuery):
		fail(w, http.StatusBadRequest, "录像名称或分页参数无效")
	case errors.Is(err, recording.ErrRecordingScanBudget), errors.Is(err, context.DeadlineExceeded):
		fail(w, http.StatusServiceUnavailable, "已达到录像目录扫描上限")
	case errors.Is(err, context.Canceled):
		return
	default:
		fail(w, http.StatusServiceUnavailable, "暂时无法读取录像")
	}
}

func readMediaQuery(r *http.Request, allowed ...string) (url.Values, bool) {
	if len(r.URL.RawQuery) > 4096 {
		return nil, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || q.Get("source") == "" {
		return nil, false
	}
	for key, values := range q {
		if len(values) != 1 || !slices.Contains(allowed, key) {
			return nil, false
		}
	}
	return q, true
}

func (s *Server) readRecording(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
	if r.Method != http.MethodGet && (r.Method != http.MethodHead || r.URL.Path != recordingContentPath) {
		fail(w, http.StatusMethodNotAllowed, "请使用 GET 读取录像")
		return
	}
	list := r.URL.Path == recordingFilesPath
	allowed := []string{"source", "file"}
	if list {
		allowed = []string{"source", "before", "limit"}
	}
	q, ok := readMediaQuery(r, allowed...)
	if account != nil && (!ok || !slices.Contains(account.RecordingRead, q.Get("source"))) {
		fail(w, http.StatusForbidden, "此账号没有访问权限")
		return
	}
	if !ok {
		recordingFailure(w, recording.ErrRecordingQuery)
		return
	}
	if !list && q.Get("file") == "" {
		recordingFailure(w, recording.ErrRecordingQuery)
		return
	}
	if app.Lite {
		fail(w, http.StatusNotFound, "查看本地录像需要 Standard 版")
		return
	}
	if s.gateway == nil {
		fail(w, http.StatusConflict, "请随网关启动工作台")
		return
	}
	if list {
		s.listRecording(w, r, q)
		return
	}
	s.downloadRecording(w, r, q)
}

func (s *Server) listRecording(w http.ResponseWriter, r *http.Request, q url.Values) {
	limit := 25
	if q.Has("limit") {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > recording.MaxCatalogPage {
			recordingFailure(w, recording.ErrRecordingQuery)
			return
		}
	}
	if !s.recordingListMu.TryLock() {
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "正在读取录像目录，请稍后重试")
		return
	}
	defer s.recordingListMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	page, err := s.gateway.RecordingFiles(ctx, q.Get("source"), q.Get("before"), limit)
	if err != nil {
		recordingFailure(w, err)
		return
	}
	respond(w, http.StatusOK, page)
}

func (s *Server) downloadRecording(w http.ResponseWriter, r *http.Request, q url.Values) {
	if !s.recordingReadMu.TryLock() {
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "已有录像下载，请稍后重试")
		return
	}
	defer s.recordingReadMu.Unlock()
	file, item, err := s.gateway.OpenRecording(q.Get("source"), q.Get("file"))
	if err != nil {
		recordingFailure(w, err)
		return
	}
	defer file.Close()
	if value := r.Header.Get("Range"); strings.Contains(value, ",") || len(value) > 80 || len(r.Header.Values("Range")) > 1 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", item.Size))
		fail(w, http.StatusRequestedRangeNotSatisfiable, "录像下载每次只支持一个字节范围")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recordingReadTimeout)
	defer cancel()
	ctrl := http.NewResponseController(w)
	if err := ctrl.SetWriteDeadline(time.Now().Add(recordingReadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		fail(w, http.StatusServiceUnavailable, "无法建立录像下载")
		return
	}
	defer ctrl.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "video/mpeg")
	w.Header().Set("Content-Disposition", "attachment; filename="+item.Name)
	reader := &assetVideoReader{ctx: ctx, section: io.NewSectionReader(file, 0, item.Size)}
	http.ServeContent(w, r, item.Name, time.Time{}, reader)
}
