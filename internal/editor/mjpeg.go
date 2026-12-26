package editor

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"os/exec"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

const maxPreviewJPEGBytes = 8 << 20

// streamPreviewMJPEG is a bounded compatibility path for HTTP LAN pages where
// WebCodecs is unavailable because the browser does not mark the origin secure.
// It decodes one subscribed PS stream in one low-rate FFmpeg process.
func (s *Server) streamPreviewMJPEG(w http.ResponseWriter, r *http.Request, sub media.Subscriber) {
	defer sub.Stop()
	release, ok := s.previewSlots.acquire(r.URL.Query().Get("compare_id"))
	if !ok {
		fail(w, http.StatusTooManyRequests, "兼容预览正在占用解码器，请稍后重试")
		return
	}
	defer release()
	path, err := ffmpeginfo.Executable()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "局域网 HTTP 预览需要安装 FFmpeg，或从可信 HTTPS 来源访问以启用浏览器 WebCodecs")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	ctrl := http.NewResponseController(w)
	if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	multipartWriter := multipart.NewWriter(w)
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+multipartWriter.Boundary())
	w.Header().Set("Cache-Control", "no-store")
	if err := ctrl.Flush(); err != nil {
		return
	}
	if err := ctrl.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	var cmd *exec.Cmd
	var input io.WriteCloser
	readerDone := make(chan error, 1)
	codec := media.Codec("")
	waitingForKeyframe := true
	parts := make([][]byte, 0, 4)
	for frame := range sub.Frames(ctx) {
		if frame.Discontinuity || frame.RecoveryRequired {
			waitingForKeyframe = true
		}
		if frame.Codec != media.CodecH264 && frame.Codec != media.CodecH265 {
			continue
		}
		if frame.Codec != codec {
			if codec != "" {
				break // Reopen on a codec switch so the decoder input format is exact.
			}
			if !frame.Random {
				continue
			}
			var startErr error
			cmd, input, startErr = startPreviewDecoder(ctx, path, frame.Codec, multipartWriter, ctrl, cancel, readerDone)
			if startErr != nil {
				return
			}
			codec = frame.Codec
		}
		if waitingForKeyframe && !frame.Random {
			continue
		}
		parts, size := videoParts(frame.Payload, parts[:0])
		if size == 0 {
			clear(parts)
			waitingForKeyframe = true
			continue
		}
		for _, part := range parts {
			if _, err := input.Write(part); err != nil {
				cancel()
				break
			}
		}
		clear(parts)
		waitingForKeyframe = false
		select {
		case <-ctx.Done():
			break
		default:
		}
		if ctx.Err() != nil {
			break
		}
	}
	if input != nil {
		_ = input.Close()
	}
	if cmd != nil {
		_ = cmd.Wait()
		if ctx.Err() == nil {
			cancel()
		}
		if err := <-readerDone; err != nil && ctx.Err() == nil {
			cancel()
		}
	}
	_ = multipartWriter.Close()
}

func startPreviewDecoder(ctx context.Context, path string, codec media.Codec, output *multipart.Writer, ctrl *http.ResponseController, cancel context.CancelFunc, readerDone chan<- error) (*exec.Cmd, io.WriteCloser, error) {
	inputFormat := "h264"
	if codec == media.CodecH265 {
		inputFormat = "hevc"
	}
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-loglevel", "error", "-nostdin", "-threads", "1", "-filter_threads", "1",
		"-probesize", "32768", "-analyzeduration", "100000", "-f", inputFormat, "-i", "pipe:0", "-an", "-vf", "fps=8,scale=w='min(960,iw)':h=-2",
		"-threads", "1", "-c:v", "mjpeg", "-q:v", "7", "-f", "mpjpeg", "-boundary_tag", "ffmpeg", "pipe:1")
	cmd.Env = ffmpeginfo.ChildEnv()
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, nil, err
	}
	go func() {
		err := forwardPreviewMJPEG(output, ctrl, stdout)
		if err != nil {
			cancel()
		}
		readerDone <- err
	}()
	return cmd, stdin, nil
}

func forwardPreviewMJPEG(output *multipart.Writer, ctrl *http.ResponseController, source io.Reader) error {
	reader := multipart.NewReader(source, "ffmpeg")
	for {
		part, err := reader.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		lengthText := part.Header.Get("Content-Length")
		length, err := strconv.ParseInt(strings.TrimSpace(lengthText), 10, 64)
		if err != nil || length <= 0 || length > maxPreviewJPEGBytes || !strings.EqualFold(part.Header.Get("Content-Type"), "image/jpeg") {
			_ = part.Close()
			return errors.New("invalid FFmpeg preview frame")
		}
		if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			_ = part.Close()
			return err
		}
		header := make(textproto.MIMEHeader)
		header.Set("Content-Type", "image/jpeg")
		header.Set("Content-Length", strconv.FormatInt(length, 10))
		destination, err := output.CreatePart(header)
		if err != nil {
			_ = part.Close()
			return err
		}
		if _, err := io.CopyN(destination, part, length); err != nil {
			_ = part.Close()
			return err
		}
		if err := part.Close(); err != nil {
			return err
		}
		if err := ctrl.Flush(); err != nil {
			return err
		}
		if err := ctrl.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
}
