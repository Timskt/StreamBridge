package editor

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/app"
)

// The editing, global read-only and scoped viewer routes all use the same
// limits and exact source selection. A history is only defined for a base input.
func (s *Server) readSourceHistory(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "请使用 GET 读取历史")
		return
	}
	allowed := []string{"source", "seconds", "offset_seconds"}
	replay := r.URL.Path == "/api/source-history/replay"
	if replay {
		allowed = append(allowed, "format")
	}
	q, ok := readMediaQuery(r, allowed...)
	sourceID := q.Get("source")
	if account != nil && (!ok || !slices.Contains(account.HistoryRead, sourceID)) {
		fail(w, http.StatusForbidden, "此账号没有访问权限")
		return
	}
	if !ok {
		fail(w, http.StatusBadRequest, "历史查询需要唯一的来源 ID")
		return
	}
	if strings.ContainsAny(sourceID, "/#") {
		fail(w, http.StatusNotFound, "该画面未启用原画历史缓存")
		return
	}
	if s.gateway == nil {
		fail(w, http.StatusConflict, "请随网关启动工作台")
		return
	}
	seconds := 10
	offsetSeconds := 0
	if raw := q.Get("seconds"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 3600 {
			fail(w, http.StatusBadRequest, "seconds 必须是 1-3600")
			return
		}
		seconds = parsed
	}
	if raw := q.Get("offset_seconds"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 || parsed > 3600 {
			fail(w, http.StatusBadRequest, "offset_seconds 必须是 0-3600")
			return
		}
		offsetSeconds = parsed
	}
	until := time.Now().Add(-time.Duration(offsetSeconds) * time.Second)
	since := until.Add(-time.Duration(seconds) * time.Second)
	if !replay {
		if !s.historyIndexMu.TryLock() {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusTooManyRequests, "正在读取历史索引，请稍后重试")
			return
		}
		defer s.historyIndexMu.Unlock()
		frames, ok := s.gateway.SourceHistoryRange(sourceID, since, until)
		if !ok {
			fail(w, http.StatusNotFound, "该来源未启用历史缓存")
			return
		}
		ctrl := http.NewResponseController(w)
		if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
		respond(w, http.StatusOK, map[string]any{"source": sourceID, "seconds": seconds, "offset_seconds": offsetSeconds, "frames": frames})
		return
	}
	if !s.replayMu.TryLock() {
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "已有历史导出正在处理，请稍后重试")
		return
	}
	defer s.replayMu.Unlock()

	const maxReplayBytes = 64 << 20
	format := q.Get("format")
	if format != "" && format != "preview" && format != "mjpeg" {
		fail(w, http.StatusBadRequest, "format 只支持 preview 或 mjpeg")
		return
	}
	generation := s.gateway.HistoryReplayContext(sourceID)
	if generation == nil {
		fail(w, http.StatusNotFound, "该来源未启用历史缓存")
		return
	}
	w, r, release := bindHistoryReplay(w, r, generation)
	defer release()
	if format == "preview" || format == "mjpeg" {
		if account != nil && seconds > 60 {
			fail(w, http.StatusBadRequest, "历史预览最长 60 秒，可导出更长的 PS 时间窗")
			return
		}
		units, ok, err := s.gateway.SourceHistoryUnitsRangeLimited(sourceID, since, until, maxReplayBytes)
		if !ok {
			fail(w, http.StatusNotFound, "该来源未启用历史缓存")
			return
		}
		if err != nil {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusRequestEntityTooLarge, "历史预览超过 64 MiB 输出上限，请缩短时间范围")
			return
		}
		if format == "preview" {
			s.streamHistoryPreview(w, r, units)
		} else if !hasHistoryVideo(units) {
			w.WriteHeader(http.StatusNoContent)
		} else {
			s.streamHistoryMJPEG(w, r, units)
		}
		return
	}
	data, ok, err := s.gateway.SourceHistoryPSRange(sourceID, since, until, maxReplayBytes)
	if !ok {
		fail(w, http.StatusNotFound, "该来源未启用历史缓存")
		return
	}
	if err != nil {
		if errors.Is(err, app.ErrHistoryReplayLimit) {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusRequestEntityTooLarge, "历史回放超过 64 MiB 输出上限，请缩短时间范围")
			return
		}
		fail(w, http.StatusUnprocessableEntity, "历史回放无法封装，请检查关键帧和时间戳")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "video/mpeg")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-history.ps")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if len(data) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ctrl := http.NewResponseController(w)
	if err := ctrl.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	for len(data) > 0 {
		chunk := min(len(data), 32<<10)
		if n, err := w.Write(data[:chunk]); err != nil || n != chunk {
			return
		}
		data = data[chunk:]
	}
}

// Check again at write time, including buffered preview/MJPEG output. A slow
// client cannot delay invalidation by holding the ring lock in a network call.
type historyReplayWriter struct {
	http.ResponseWriter
	ctx        context.Context
	generation context.Context
}

func bindHistoryReplay(w http.ResponseWriter, r *http.Request, generation context.Context) (http.ResponseWriter, *http.Request, func()) {
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(generation, cancel)
	if generation.Err() != nil {
		cancel()
	}
	return historyReplayWriter{ResponseWriter: w, ctx: ctx, generation: generation}, r.WithContext(ctx), func() {
		stop()
		cancel()
	}
}

func (w historyReplayWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w historyReplayWriter) canceled() error {
	if err := w.generation.Err(); err != nil {
		return err
	}
	return w.ctx.Err()
}

func (w historyReplayWriter) FlushError() error {
	if err := w.canceled(); err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w historyReplayWriter) Write(p []byte) (int, error) {
	if err := w.canceled(); err != nil {
		return 0, err
	}
	return w.ResponseWriter.Write(p)
}
