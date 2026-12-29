package editor

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

type detectionSampleJPEG struct{ bytes.Buffer }

func (b *detectionSampleJPEG) Write(p []byte) (int, error) {
	if len(p) > maxPreviewJPEGBytes-b.Len() {
		return 0, errors.New("detection JPEG exceeds snapshot limit")
	}
	return b.Buffer.Write(p)
}

// One snapshot at a time. Decode only the next complete random access
// picture, so idle low-memory gateways retain no decoder or image cache.
func (s *Server) jpeg(w http.ResponseWriter, r *http.Request, event *detectionCommand, boxes []app.DetectionBox) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["detection_sample"]) > 0 && (event != nil || len(query["detection_sample"]) != 1 || query.Get("detection_sample") != "1" || len(query["source"]) != 1) {
		fail(w, 400, "请检查截图参数")
		return
	}
	stream, sample := query.Get("source"), query.Get("detection_sample") == "1"
	if sample && w.Header().Get("X-StreamBridge-Role") != "editor" {
		fail(w, 403, "检测采样需要编辑权限")
		return
	}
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
	if sample {
		sub, err = s.gateway.DetectionSampleUnits(stream)
		if err != nil {
			detectionError(w, err)
			return
		}
		ok = true
	} else if event == nil {
		sub, ok = s.gateway.Units(stream)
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
		if frame.Unit == nil || !frame.Random || !frame.Unit.IsVideo() || (event != nil || sample) && frame.Unit.Placeholder {
			continue
		}
		if !sample {
			sub.Stop()
		}
		codec := "h264"
		if frame.Codec == media.CodecH265 {
			codec = "hevc"
		}
		cmd := exec.CommandContext(ctx, path, "-v", "error", "-nostdin", "-threads", "2", "-protocol_whitelist", "pipe", "-f", codec, "-i", "pipe:0", "-frames:v", "1", "-c:v", "mjpeg", "-threads", "1", "-q:v", "3", "-f", "image2pipe", "pipe:1")
		cmd.Env = ffmpeginfo.ChildEnv()
		cmd.Stdin = bytes.NewReader(frame.Unit.AnnexB())
		var image []byte
		if sample {
			var output detectionSampleJPEG
			cmd.Stdout = &output
			err = cmd.Run()
			image = output.Bytes()
		} else {
			image, err = cmd.Output()
		}
		if err != nil || len(image) < 4 {
			fail(w, 502, "无法解码关键帧")
			return
		}
		if valid != nil && !valid() {
			fail(w, 409, "检测已更新或过期，请重新提交")
			return
		}
		if sample {
			size, err := jpeg.DecodeConfig(bytes.NewReader(image))
			if err != nil {
				fail(w, 502, "无法读取采样画幅")
				return
			}
			token, err := s.gateway.SignDetectionSample(stream, sub, frame, size.Width, size.Height)
			if err != nil {
				detectionError(w, err)
				return
			}
			w.Header().Set("X-StreamBridge-Detection-Sample", token)
			w.Header().Set("X-StreamBridge-Detection-Width", strconv.Itoa(size.Width))
			w.Header().Set("X-StreamBridge-Detection-Height", strconv.Itoa(size.Height))
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(image)
		return
	}
	fail(w, 504, "等待可解码关键帧超时")
}
