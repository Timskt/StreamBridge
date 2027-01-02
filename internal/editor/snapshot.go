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
		return 0, errors.New("JPEG exceeds snapshot limit")
	}
	return b.Buffer.Write(p)
}

func (s *Server) reserveLiveSnapshot() (func(), string, error) {
	if !s.snapshotMu.TryLock() {
		return nil, "", errWorkflowSnapshotBusy
	}
	release, ok := s.previewSlots.acquireSnapshot()
	if !ok {
		s.snapshotMu.Unlock()
		return nil, "", errWorkflowSnapshotBusy
	}
	path, err := ffmpeginfo.Executable()
	if err != nil {
		release()
		s.snapshotMu.Unlock()
		return nil, "", errWorkflowSnapshotDecode
	}
	return func() {
		release()
		s.snapshotMu.Unlock()
	}, path, nil
}

func (s *Server) decodeLiveSnapshot(ctx context.Context, path string, frame media.PSFrame) ([]byte, error) {
	codec := "h264"
	if frame.Codec == media.CodecH265 {
		codec = "hevc"
	}
	cmd := exec.CommandContext(ctx, path, "-v", "error", "-nostdin", "-xerror", "-threads", "2", "-protocol_whitelist", "pipe", "-max_pixels", "9216000",
		"-f", codec, "-i", "pipe:0", "-an", "-frames:v", "1", "-c:v", "mjpeg", "-threads", "1", "-q:v", "3", "-f", "image2pipe", "pipe:1")
	cmd.Env = ffmpeginfo.ChildEnv()
	cmd.Stdin = bytes.NewReader(frame.Unit.AnnexB())
	var output detectionSampleJPEG
	cmd.Stdout = &output
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer s.previewSlots.track(cmd.Process.Pid)()
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	if _, err := jpeg.DecodeConfig(bytes.NewReader(output.Bytes())); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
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
	release, path, err := s.reserveLiveSnapshot()
	if errors.Is(err, errWorkflowSnapshotBusy) {
		historySnapshotBusy(w)
		return
	}
	if err != nil {
		fail(w, 503, "截图需要 FFmpeg")
		return
	}
	defer release()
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
		// Keep the branch active through decoding and validation. Stopping its
		// last subscription can flush the generation selected for this snapshot.
		image, err := s.decodeLiveSnapshot(ctx, path, frame)
		if err != nil {
			fail(w, 502, "无法解码关键帧")
			return
		}
		if event == nil && !sample && !s.gateway.CurrentSnapshotUnits(stream, sub, frame.Generation()) {
			fail(w, 409, "截图时画面已更新，请重新截图")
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
