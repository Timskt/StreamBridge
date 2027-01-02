package editor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

const sourceHistorySnapshotPath = "/api/source-history/snapshot"

// Coordinates use thousandths of the decoded frame so a region is stable
// across resolution changes and independent of browser scaling.
type historySnapshotRegion struct{ x, y, width, height int }

func historySnapshotRequest(q url.Values, now time.Time) (time.Time, historySnapshotRegion, bool) {
	at, hasAt := q["at_unix_ms"]
	offset, hasOffset := q["offset_seconds"]
	if hasAt == hasOffset {
		return time.Time{}, historySnapshotRegion{}, false
	}
	var target time.Time
	switch {
	case hasAt:
		millis, err := strconv.ParseInt(at[0], 10, 64)
		if err != nil || millis < now.Add(-time.Hour).UnixMilli() || millis > now.UnixMilli() {
			return time.Time{}, historySnapshotRegion{}, false
		}
		// Include the entire selected millisecond, including a frame whose
		// nanoseconds were truncated by the metadata index.
		target = time.UnixMilli(millis).Add(time.Millisecond - time.Nanosecond)
	case hasOffset:
		seconds, err := strconv.Atoi(offset[0])
		if err != nil || seconds < 0 || seconds > 3600 {
			return time.Time{}, historySnapshotRegion{}, false
		}
		target = now.Add(-time.Duration(seconds) * time.Second)
	}
	if !q.Has("region") {
		return target, historySnapshotRegion{}, true
	}
	parts := strings.Split(q.Get("region"), ",")
	if len(parts) != 4 {
		return time.Time{}, historySnapshotRegion{}, false
	}
	var values [4]int
	for i, raw := range parts {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 || value > 1000 {
			return time.Time{}, historySnapshotRegion{}, false
		}
		values[i] = value
	}
	x, y, width, height := values[0], values[1], values[2], values[3]
	if width == 0 || height == 0 || x+width > 1000 || y+height > 1000 {
		return time.Time{}, historySnapshotRegion{}, false
	}
	return target, historySnapshotRegion{x, y, width, height}, true
}

func (region historySnapshotRegion) filter(pts int64) string {
	// The muxer keeps PTS/DTS in their original decode order. It adds 40 ms,
	// and quantizes to milliseconds before writing its 90 kHz wire clock.
	filter := fmt.Sprintf("select='eq(pts,%d)'", (media.MillisecondsFrom90k(pts)+40)*90)
	if region.width == 0 {
		return filter
	}
	return filter + fmt.Sprintf(",crop=w='ceil(iw*%d/1000)-floor(iw*%d/1000)':h='ceil(ih*%d/1000)-floor(ih*%d/1000)':x='floor(iw*%d/1000)':y='floor(ih*%d/1000)':exact=1",
		region.x+region.width, region.x, region.y+region.height, region.y, region.x, region.y)
}

func (s *Server) readHistorySnapshot(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "请使用 GET 导出历史截图")
		return
	}
	q, ok := readMediaQuery(r, "source", "at_unix_ms", "offset_seconds", "region")
	sourceID := q.Get("source")
	if account != nil && (!ok || !slices.Contains(account.HistoryRead, sourceID)) {
		fail(w, http.StatusForbidden, "此账号没有访问权限")
		return
	}
	now := time.Now()
	at, region, valid := historySnapshotRequest(q, now)
	if !ok || !valid {
		fail(w, http.StatusBadRequest, "请选择唯一来源，填写 at_unix_ms 或 offset_seconds，并检查截图区域")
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
	if !s.replayMu.TryLock() {
		historySnapshotBusy(w)
		return
	}
	defer s.replayMu.Unlock()
	if !s.snapshotMu.TryLock() {
		historySnapshotBusy(w)
		return
	}
	defer s.snapshotMu.Unlock()
	generation := s.gateway.HistoryReplayContext(sourceID)
	if generation == nil {
		fail(w, http.StatusNotFound, "该来源未启用历史缓存")
		return
	}
	w, r, endReplay := bindHistoryReplay(w, r, generation)
	defer endReplay()
	units, exists, err := s.gateway.SourceHistorySnapshotUnits(sourceID, at, now)
	if !exists {
		fail(w, http.StatusNotFound, "该来源未启用历史缓存")
		return
	}
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "截图解码超过 24 MiB、240 帧或 15 秒上限，请选另一时刻")
		return
	}
	if len(units) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	release, ok := s.previewSlots.acquire("")
	if !ok {
		historySnapshotBusy(w)
		return
	}
	defer release()
	path, err := ffmpeginfo.Executable()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "历史截图需要 FFmpeg")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	image, err := s.decodeHistorySnapshot(ctx, path, units, region)
	if r.Context().Err() != nil {
		return
	}
	if ctx.Err() != nil {
		fail(w, http.StatusGatewayTimeout, "历史截图解码超时")
		return
	}
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "无法解码指定的历史帧，请选另一时刻")
		return
	}
	ctrl := http.NewResponseController(w)
	defer ctrl.SetWriteDeadline(time.Time{})
	if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	frame := units[len(units)-1]
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-history.jpg")
	w.Header().Set("Content-Length", strconv.Itoa(len(image)))
	w.Header().Set("X-StreamBridge-Capture-Unix-Ms", strconv.FormatInt(frame.Received.UnixMilli(), 10))
	w.Header().Set("X-StreamBridge-Video-PTS90k", strconv.FormatInt(frame.PTS90k, 10))
	_, _ = w.Write(image)
}

func historySnapshotBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	fail(w, http.StatusTooManyRequests, "已有截图、历史导出或兼容预览正在处理，请稍后重试")
}

func (s *Server) decodeHistorySnapshot(ctx context.Context, path string, units []media.AccessUnit, region historySnapshotRegion) ([]byte, error) {
	startDTS := units[0].DTS90k
	targetPTS := units[len(units)-1].PTS90k - startDTS
	// Reject ambiguous or corrupt clocks before starting FFmpeg. Returning an
	// earlier picture with the chosen frame's metadata would mislabel evidence.
	const maxTimeline = 3600 * 90000
	if targetPTS < 0 || targetPTS > maxTimeline {
		return nil, errors.New("historical frame timestamp out of bounds")
	}
	for _, unit := range units[:len(units)-1] {
		pts, dts := unit.PTS90k-startDTS, unit.DTS90k-startDTS
		if pts < 0 || pts > maxTimeline || dts < 0 || dts > maxTimeline || pts/90 == targetPTS/90 {
			return nil, errors.New("historical frame timestamp is ambiguous")
		}
	}
	muxer, err := media.NewProgramMuxer(units[0].Codec, "")
	if err != nil {
		return nil, err
	}
	filter := "settb=1/90000," + region.filter(targetPTS)
	cmd := exec.CommandContext(ctx, path, "-v", "error", "-nostdin", "-xerror", "-threads", "1", "-filter_threads", "1", "-copyts",
		"-probesize", "8388608", "-analyzeduration", "500000", "-protocol_whitelist", "pipe", "-max_pixels", "9216000", "-f", "mpeg", "-i", "pipe:0",
		"-an", "-vsync", "0", "-vf", filter, "-frames:v", "1", "-c:v", "mjpeg", "-threads", "1", "-q:v", "3", "-f", "image2pipe", "pipe:1")
	cmd.Env = ffmpeginfo.ChildEnv()
	var output detectionSampleJPEG
	cmd.Stdout = &output
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		return nil, err
	}
	defer s.previewSlots.track(cmd.Process.Pid)()
	written := make(chan error, 1)
	go func() {
		defer input.Close()
		for _, unit := range units {
			if err := ctx.Err(); err != nil {
				written <- err
				return
			}
			unit.PTS90k -= startDTS
			unit.DTS90k -= startDTS
			if err := muxer.WriteUnit(input, unit); err != nil {
				written <- err
				return
			}
		}
		written <- nil
	}()
	err = cmd.Wait()
	if writeErr := <-written; err != nil || writeErr != nil && !errors.Is(writeErr, io.ErrClosedPipe) {
		return nil, errors.Join(err, writeErr)
	}
	if _, err := jpeg.DecodeConfig(bytes.NewReader(output.Bytes())); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}
