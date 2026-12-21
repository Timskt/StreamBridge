package editor

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"streambridge/internal/media"
)

// One snapshot at a time. Decode only the next complete random access
// picture, so idle low-memory gateways retain no decoder or image cache.
func (s *Server) jpeg(w http.ResponseWriter, r *http.Request) {
	if !s.snapshotMu.TryLock() {
		fail(w, 429, "正在截图，请稍后重试")
		return
	}
	defer s.snapshotMu.Unlock()
	name := os.Getenv("STREAMBRIDGE_FFMPEG")
	if name == "" {
		name = "ffmpeg"
	} else if !filepath.IsAbs(name) {
		fail(w, 503, "请配置 FFmpeg 的绝对路径")
		return
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		fail(w, 503, "截图需要 FFmpeg")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	sub, ok := s.gateway.Units(r.URL.Query().Get("source"))
	if !ok {
		fail(w, 409, "源或滤镜不存在，或已达到会话上限")
		return
	}
	defer sub.Stop()
	for frame := range sub.Frames(ctx) {
		if !frame.Random || !frame.Unit.IsVideo() {
			continue
		}
		sub.Stop()
		codec := "h264"
		if frame.Codec == media.CodecH265 {
			codec = "hevc"
		}
		cmd := exec.CommandContext(ctx, path, "-v", "error", "-nostdin", "-threads", "2", "-protocol_whitelist", "pipe", "-f", codec, "-i", "pipe:0", "-frames:v", "1", "-c:v", "mjpeg", "-threads", "1", "-q:v", "3", "-f", "image2pipe", "pipe:1")
		cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = bytes.NewReader(frame.Unit.AnnexB())
		image, err := cmd.Output()
		if err != nil || len(image) < 4 {
			fail(w, 502, "无法解码关键帧")
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(image)
		return
	}
	fail(w, 504, "等待可解码关键帧超时")
}
