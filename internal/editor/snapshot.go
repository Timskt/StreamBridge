package editor

import (
	"bytes"
	"context"
	"net/http"
	"os/exec"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

// One snapshot at a time. Decode only the next complete random access
// picture, so idle low-memory gateways retain no decoder or image cache.
func (s *Server) jpeg(w http.ResponseWriter, r *http.Request, event *detectionCommand, boxes []app.DetectionBox) {
	if !s.snapshotMu.TryLock() {
		fail(w, 429, "正在截图，请稍后重试")
		return
	}
	defer s.snapshotMu.Unlock()
	path, err := ffmpeginfo.Executable()
	if err != nil {
		fail(w, 503, "截图需要 FFmpeg")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	var sub media.Subscriber
	var valid func() bool
	var ok bool
	if event == nil {
		sub, ok = s.gateway.Units(r.URL.Query().Get("source"))
	} else {
		if err := s.gateway.UpdateDetections(event.Source, event.FilterID, *event.TTLSeconds, boxes); err != nil {
			detectionError(w, err)
			return
		}
		sub, valid, ok = s.gateway.DetectionFrames(event.Source, event.FilterID, boxes)
	}
	if !ok {
		fail(w, 409, "源或滤镜不存在，或已达到会话上限")
		return
	}
	defer sub.Stop()
	for frame := range sub.Frames(ctx) {
		if frame.Unit == nil || !frame.Random || !frame.Unit.IsVideo() || event != nil && frame.Unit.Placeholder {
			continue
		}
		sub.Stop()
		codec := "h264"
		if frame.Codec == media.CodecH265 {
			codec = "hevc"
		}
		cmd := exec.CommandContext(ctx, path, "-v", "error", "-nostdin", "-threads", "2", "-protocol_whitelist", "pipe", "-f", codec, "-i", "pipe:0", "-frames:v", "1", "-c:v", "mjpeg", "-threads", "1", "-q:v", "3", "-f", "image2pipe", "pipe:1")
		cmd.Env = ffmpeginfo.ChildEnv()
		cmd.Stdin = bytes.NewReader(frame.Unit.AnnexB())
		image, err := cmd.Output()
		if err != nil || len(image) < 4 {
			fail(w, 502, "无法解码关键帧")
			return
		}
		if valid != nil && !valid() {
			fail(w, 409, "检测已更新或过期，请重新提交")
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(image)
		return
	}
	fail(w, 504, "等待可解码关键帧超时")
}
