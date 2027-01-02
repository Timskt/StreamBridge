package editor

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os/exec"
	"time"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

const maxHistoryAccessUnitBytes = 8 << 20
const maxHistoryPreviewBytes = 64 << 20

func historyAccessUnitSize(unit media.AccessUnit) int {
	size := 0
	for _, nalu := range unit.NALUs {
		size += 4 + len(nalu)
	}
	return size
}

func hasHistoryVideo(units []media.AccessUnit) bool {
	for _, unit := range units {
		if unit.IsVideo() && len(unit.NALUs) != 0 {
			return true
		}
	}
	return false
}

func writeHistoryPreviewRecord(w io.Writer, unit media.AccessUnit) error {
	if !unit.IsVideo() || len(unit.NALUs) == 0 {
		return nil
	}
	size := historyAccessUnitSize(unit)
	if size <= 0 || size > maxHistoryAccessUnitBytes {
		return errors.New("historical preview access unit exceeds its limit")
	}
	var header [10]byte
	binary.BigEndian.PutUint32(header[:4], uint32(size))
	if unit.Codec == media.CodecH264 {
		header[4] = 1
	} else {
		header[4] = 2
	}
	if unit.Random {
		header[5] = 1
	}
	binary.BigEndian.PutUint32(header[6:], uint32(unit.PTS90k))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	for _, nalu := range unit.NALUs {
		if _, err := w.Write([]byte{0, 0, 0, 1}); err != nil {
			return err
		}
		if _, err := w.Write(nalu); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) streamHistoryPreview(w http.ResponseWriter, r *http.Request, units []media.AccessUnit) {
	firstReceived := time.Time{}
	foundVideo := false
	total := 0
	for _, unit := range units {
		if !unit.IsVideo() || len(unit.NALUs) == 0 {
			continue
		}
		if historyAccessUnitSize(unit) > maxHistoryAccessUnitBytes {
			fail(w, http.StatusRequestEntityTooLarge, "历史关键帧超过 8 MiB 单帧上限")
			return
		}
		frameBytes := 10 + historyAccessUnitSize(unit)
		if frameBytes > maxHistoryPreviewBytes-total {
			fail(w, http.StatusRequestEntityTooLarge, "历史预览超过 64 MiB 输出上限")
			return
		}
		total += frameBytes
		if !foundVideo {
			firstReceived = unit.Received
			if firstReceived.IsZero() {
				firstReceived = time.Now()
			}
			foundVideo = true
		}
	}
	if !foundVideo {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	ctrl := http.NewResponseController(w)
	defer ctrl.SetWriteDeadline(time.Time{})
	if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	buffer := bufio.NewWriterSize(w, 32<<10)
	if err := ctrl.Flush(); err != nil {
		return
	}
	if err := ctrl.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	last := time.Duration(0)
	playbackStarted := time.Now()
	for _, unit := range units {
		if r.Context().Err() != nil {
			return
		}
		if !unit.IsVideo() || len(unit.NALUs) == 0 {
			continue
		}
		delay := unit.Received.Sub(firstReceived)
		if delay < last {
			delay = last
		}
		last = delay
		if wait := time.Until(playbackStarted.Add(delay)); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
		if err := writeHistoryPreviewRecord(buffer, unit); err != nil || buffer.Flush() != nil || ctrl.Flush() != nil {
			return
		}
	}
}

func (s *Server) streamHistoryMJPEG(w http.ResponseWriter, r *http.Request, units []media.AccessUnit) {
	release, ok := s.previewSlots.acquire("")
	if !ok {
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "兼容预览正在占用解码器，请稍后重试")
		return
	}
	defer release()
	path, err := ffmpeginfo.Executable()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "历史兼容预览需要安装 FFmpeg，或从可信 HTTPS 来源访问以启用浏览器 WebCodecs")
		return
	}
	var videoCodec, audioCodec media.Codec
	for _, unit := range units {
		if unit.IsVideo() {
			if videoCodec != "" && videoCodec != unit.Codec {
				fail(w, http.StatusUnprocessableEntity, "历史预览窗口包含多种视频编码")
				return
			}
			videoCodec = unit.Codec
		}
		if unit.IsAudio() {
			if audioCodec != "" && audioCodec != unit.Codec {
				fail(w, http.StatusUnprocessableEntity, "历史预览窗口包含多种音频编码")
				return
			}
			audioCodec = unit.Codec
		}
	}
	muxer, err := media.NewProgramMuxer(videoCodec, audioCodec)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "历史预览无法封装")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-loglevel", "error", "-nostdin", "-threads", "1", "-filter_threads", "1",
		"-re", "-f", "mpeg", "-i", "pipe:0", "-an", "-vsync", "0", "-vf", previewVideoFilter,
		"-threads", "1", "-c:v", "mjpeg", "-q:v", "7", "-f", "mpjpeg", "-boundary_tag", "ffmpeg", "pipe:1")
	cmd.Env = ffmpeginfo.ChildEnv()
	cmd.Stderr = io.Discard
	input, err := cmd.StdinPipe()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "无法启动历史兼容预览")
		return
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		fail(w, http.StatusServiceUnavailable, "无法启动历史兼容预览")
		return
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		fail(w, http.StatusServiceUnavailable, "无法启动历史兼容预览")
		return
	}
	defer s.previewSlots.track(cmd.Process.Pid)()
	writerDone := make(chan struct{})
	go func() {
		for _, unit := range units {
			if ctx.Err() != nil {
				break
			}
			if err := muxer.WriteUnit(input, unit); err != nil {
				break
			}
		}
		_ = input.Close()
		close(writerDone)
	}()
	ctrl := http.NewResponseController(w)
	multipartWriter := multipart.NewWriter(w)
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+multipartWriter.Boundary())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(previewMaxFPSHeader, previewMaxFPS)
	if ctrl.Flush() == nil {
		_ = forwardPreviewMJPEG(multipartWriter, ctrl, output)
	}
	cancel()
	_ = input.Close()
	_ = cmd.Wait()
	<-writerDone
	_ = multipartWriter.Close()
}
