package editor

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

const (
	maxPreviewJPEGBytes  = 8 << 20
	previewMaxFPSHeader  = "X-Preview-Max-Fps"
	previewMaxFPS        = "8"
	compactPreviewMaxFPS = "4"
)

// Normalize nonzero initial PTS from decoder reordering before bucketing.
// Select one picture per occupied 125 ms window. The fps filter holds the
// first picture for lookahead and duplicates slow inputs. Passthrough sync
// prevents the output from filling skipped windows with duplicate frames.
const previewVideoFilter = "setpts=PTS-STARTPTS,select='isnan(prev_selected_t)+gt(floor(t*" + previewMaxFPS + "),floor(prev_selected_t*" + previewMaxFPS + "))',scale=w='min(960,iw)':h=-2"

// Bound both pixel rate and JPEG traffic before writing to a slow LAN.
const compactPreviewFilter = "setpts=PTS-STARTPTS,select='isnan(prev_selected_t)+gt(floor(t*" + compactPreviewMaxFPS + "),floor(prev_selected_t*" + compactPreviewMaxFPS + "))',scale=w='min(480,iw)':h=-2"

// streamPreviewMJPEG is a bounded compatibility path for HTTP LAN pages where
// WebCodecs is unavailable because the browser does not mark the origin secure.
// It decodes one subscribed PS stream in one low-rate FFmpeg process.
func (s *Server) streamPreviewMJPEG(w http.ResponseWriter, r *http.Request, sub media.Subscriber) {
	defer sub.Stop()
	query := r.URL.Query()
	release, ok := s.previewSlots.acquire(query.Get("compare_id"))
	if !ok {
		w.Header().Set("Retry-After", "1")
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
	var timing previewPipeTiming
	if query.Get("compare_id") == "" {
		timing.feedback = s.previewSlots.enableFeedback(r)
		w.Header().Set("X-Preview-ID", timing.feedback.id)
	}
	multipartWriter := multipart.NewWriter(w)
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+multipartWriter.Boundary())
	w.Header().Set("Cache-Control", "no-store")
	videoFilter, maxFPS := previewVideoFilter, previewMaxFPS
	if query.Get("quality") == "compact" {
		videoFilter, maxFPS = compactPreviewFilter, compactPreviewMaxFPS
	}
	w.Header().Set(previewMaxFPSHeader, maxFPS)
	// A live decoder can retire cleanly on a codec switch. Its closing
	// boundary ends this decoder, not the user's live viewing session.
	w.Header().Set("X-StreamBridge-Preview", "live")
	if err := ctrl.Flush(); err != nil {
		return
	}
	if err := ctrl.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	s.decodeMJPEG(ctx, cancel, path, videoFilter, sub, &timing, func(stdout io.Reader, _ uint32) error {
		return forwardTimedPreview(multipartWriter, ctrl, stdout, &timing)
	})
	_ = multipartWriter.Close()
}

func (s *Server) decodeMJPEG(ctx context.Context, cancel context.CancelFunc, path, videoFilter string, sub media.Subscriber, timing *previewPipeTiming, consume func(io.Reader, uint32) error) {
	var deadline previewWriteDeadline
	var cmd *exec.Cmd
	var input io.WriteCloser
	readerDone := make(chan error, 1)
	var generation uint32
	var retire context.CancelFunc
	var untrack func()
	stop := func() {
		if cmd == nil {
			return
		}
		retire()
		_ = input.Close()
		<-readerDone
		_ = cmd.Wait()
		untrack()
		cmd = nil
	}
	defer stop()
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
		// A decoder may still have reordered frames buffered from the old
		// mask. Reap it before feeding the new random access frame, retaining
		// the HTTP request, viewer feedback and original PS subscription.
		if cmd != nil && generation != frame.Generation() {
			stop()
			codec = ""
			waitingForKeyframe = true
		}
		if frame.Codec != codec {
			if codec != "" {
				break // Reopen on a codec switch so the decoder input format is exact.
			}
			if !frame.Random {
				continue
			}
			var startErr error
			generation = frame.Generation()
			decoderCtx, stopDecoder := context.WithCancel(ctx)
			retire = stopDecoder
			onExit := func() {
				if decoderCtx.Err() == nil {
					cancel()
				}
			}
			cmd, input, startErr = startPreviewDecoder(decoderCtx, path, videoFilter, frame.Codec, onExit, readerDone, func(stdout io.Reader) error {
				return consume(stdout, generation)
			})
			if startErr != nil {
				retire()
				return
			}
			untrack = s.previewSlots.track(cmd.Process.Pid)
			codec = frame.Codec
		}
		if waitingForKeyframe && !frame.Random {
			continue
		}
		var size int
		parts, size = videoParts(frame.Payload, parts[:0])
		if size == 0 {
			clear(parts)
			waitingForKeyframe = true
			continue
		}
		timing.begin(time.Now(), frame, size)
		if err := deadline.write(input, parts, cancel); err != nil {
			cancel()
		}
		timing.end(time.Now())
		clear(parts)
		waitingForKeyframe = false
		if ctx.Err() != nil {
			break
		}
	}
}

// Bound one access unit, including every PES fragment. Anonymous Windows
// pipes lack write deadlines, so cancellation terminates the decoder and
// unblocks the writer. Never arm the timer while waiting for the next AU.
type previewWriteDeadline struct {
	timer *time.Timer
}

func (d *previewWriteDeadline) write(input io.Writer, parts [][]byte, cancel context.CancelFunc) error {
	const limit = 5 * time.Second
	if d.timer == nil {
		d.timer = time.AfterFunc(limit, cancel)
	} else {
		d.timer.Reset(limit)
	}
	var err error
	for _, part := range parts {
		var n int
		n, err = input.Write(part)
		if err != nil {
			break
		}
		if n != len(part) {
			err = io.ErrShortWrite
			break
		}
	}
	// A fired timer retires this decoder. The caller must not reuse it.
	if !d.timer.Stop() {
		return context.DeadlineExceeded
	}
	return err
}

func startPreviewDecoder(ctx context.Context, path, videoFilter string, codec media.Codec, cancel context.CancelFunc, readerDone chan<- error, consume func(io.Reader) error) (*exec.Cmd, io.WriteCloser, error) {
	inputFormat := "h264"
	if codec == media.CodecH265 {
		inputFormat = "hevc"
	}
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-loglevel", "error", "-nostdin", "-threads", "1", "-filter_threads", "1",
		"-probesize", "32", "-fpsprobesize", "0", "-analyzeduration", "1", "-f", inputFormat, "-i", "pipe:0", "-an", "-vsync", "0", "-vf", videoFilter,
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
		_ = stdout.Close()
		return nil, nil, err
	}
	go func() {
		err := consume(stdout)
		// EOF also means that the decoder can no longer accept input.
		cancel()
		readerDone <- err
	}()
	return cmd, stdin, nil
}

func forwardPreviewMJPEG(output *multipart.Writer, ctrl *http.ResponseController, source io.Reader) error {
	return forwardTimedPreview(output, ctrl, source, nil)
}

// The decoder may reorder frames and select a subset. Report input activity
// between JPEG headers, without assuming a one-to-one correspondence.
type previewPipeTiming struct {
	feedback                  *previewFeedback
	mu                        sync.Mutex
	lastStart                 time.Time
	writing                   bool
	peakGap, peakWrite        time.Duration
	peakProcessing, peakQueue time.Duration
	timed                     bool
	keyBytes                  int
	frames                    int
}

func (p *previewPipeTiming) begin(now time.Time, frame media.PSFrame, size int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.lastStart.IsZero() {
		p.peakGap = max(p.peakGap, now.Sub(p.lastStart))
	}
	p.lastStart = now
	p.writing = true
	p.frames++
	if processing, queue, ok := frame.VideoTiming(now); ok {
		p.timed = true
		p.peakProcessing = max(p.peakProcessing, processing)
		p.peakQueue = max(p.peakQueue, queue)
	}
	if frame.Random {
		p.keyBytes = max(p.keyBytes, size)
	}
}

func (p *previewPipeTiming) end(now time.Time) {
	p.mu.Lock()
	p.peakWrite = max(p.peakWrite, now.Sub(p.lastStart))
	p.writing = false
	p.mu.Unlock()
}

// The multipart writer serializes headers synchronously. Reuse each
// single-value slice on the next frame, after CreatePart has returned.
func setPreviewHeader(header textproto.MIMEHeader, key, value string) {
	if values := header[key]; len(values) == 1 {
		values[0] = value
		return
	}
	header[key] = []string{value}
}

func (p *previewPipeTiming) snapshot(now time.Time, header textproto.MIMEHeader) {
	p.mu.Lock()
	gap, write, key, count := p.peakGap, p.peakWrite, p.keyBytes, p.frames
	if !p.lastStart.IsZero() {
		age := now.Sub(p.lastStart)
		gap = max(gap, age)
		if p.writing {
			write = max(write, age)
		}
	}
	processing, queue, timed := p.peakProcessing, p.peakQueue, p.timed
	p.peakProcessing, p.peakQueue, p.timed = 0, 0, false
	p.peakGap, p.peakWrite, p.keyBytes, p.frames = 0, 0, 0, 0
	p.mu.Unlock()
	if timed {
		setPreviewHeader(header, "X-Decoder-Processing-Ms", strconv.FormatInt(processing.Milliseconds(), 10))
		setPreviewHeader(header, "X-Decoder-Queue-Ms", strconv.FormatInt(queue.Milliseconds(), 10))
	} else {
		header.Del("X-Decoder-Processing-Ms")
		header.Del("X-Decoder-Queue-Ms")
	}
	setPreviewHeader(header, "X-Decoder-Frames", strconv.Itoa(count))
	setPreviewHeader(header, "X-Decoder-Gap-Ms", strconv.FormatInt(gap.Milliseconds(), 10))
	setPreviewHeader(header, "X-Decoder-Write-Ms", strconv.FormatInt(write.Milliseconds(), 10))
	setPreviewHeader(header, "X-Decoder-Key-Bytes", strconv.Itoa(key))
}

// Count blocked decoder reads separately from multipart writes and flushing.
// Reuse the wrapper across frames and avoid an additional JPEG-sized copy.
type previewPartReader struct {
	part    io.Reader
	elapsed time.Duration
}

func (r *previewPartReader) Read(data []byte) (int, error) {
	start := time.Now()
	n, err := r.part.Read(data)
	r.elapsed += time.Since(start)
	return n, err
}

func forwardTimedPreview(output *multipart.Writer, ctrl *http.ResponseController, source io.Reader, timing *previewPipeTiming) error {
	reader := multipart.NewReader(source, "ffmpeg")
	// One scratch buffer per open preview, independent of JPEG size.
	buffer := make([]byte, 32<<10)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Type", "image/jpeg")
	var limited io.LimitedReader
	// Relative intervals only. Client and gateway need no synchronized clocks.
	var previousStart time.Time
	var previousWrite, previousRead time.Duration
	var payload previewPartReader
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
			return errors.New("invalid FFmpeg preview frame")
		}
		// Drop only complete independent JPEGs after decoding. Never hold a
		// frame for a later slot or change the source, mask or decoder state.
		if timing != nil && timing.feedback != nil && timing.feedback.reduced.Load() {
			if time.Since(previousStart) < timing.feedback.minInterval {
				limited = io.LimitedReader{R: part, N: length + 1}
				if n, err := io.CopyBuffer(io.Discard, &limited, buffer); err != nil || n != length {
					return errors.New("invalid skipped preview frame length")
				}
				continue
			}
			setPreviewHeader(header, "X-Preview-Rate", "reduced")
		}
		if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		start := time.Now()
		if !previousStart.IsZero() {
			setPreviewHeader(header, "X-Frame-Gap-Ms", strconv.FormatInt(start.Sub(previousStart).Milliseconds(), 10))
			setPreviewHeader(header, "X-Previous-Write-Ms", strconv.FormatInt(previousWrite.Milliseconds(), 10))
			setPreviewHeader(header, "X-Previous-Read-Ms", strconv.FormatInt(previousRead.Milliseconds(), 10))
		}
		if timing != nil {
			timing.snapshot(start, header)
		}
		previousStart = start
		setPreviewHeader(header, "Content-Length", strconv.FormatInt(length, 10))
		destination, err := output.CreatePart(header)
		if err != nil {
			return err
		}
		payload = previewPartReader{part: part}
		limited = io.LimitedReader{R: &payload, N: length}
		if _, err := io.CopyBuffer(destination, &limited, buffer); err != nil {
			return err
		}
		// Part.Close drains the remaining data. Reject mismatches immediately
		// instead of reading an unbounded tail or forwarding a truncated JPEG.
		if n, err := payload.Read(buffer[:1]); limited.N != 0 || n != 0 || err != io.EOF {
			return errors.New("invalid FFmpeg preview frame length")
		}
		if err := ctrl.Flush(); err != nil {
			return err
		}
		previousRead = payload.elapsed
		previousWrite = time.Since(start) - previousRead
		if err := ctrl.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
}
