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
	"sync/atomic"
	"time"

	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

const maxLiveViewers = 8

// The decoder owns the active subscription. Additional reservations are
// interchangeable, so the first browser can leave without stopping its peers.
type liveDecoder struct {
	source  media.Subscriber
	free    chan *liveJPEG
	extra   []media.Subscriber
	stopped atomic.Bool
	compact bool
	viewers map[*liveViewer]struct{}
	cancel  context.CancelFunc
	done    chan struct{}
}

type liveViewer struct {
	feedback *previewFeedback
	next     chan *liveJPEG
}

// Immutable after publication. Each viewer can retain only its current write
// and one pending frame, never a backlog of frames to catch up on.
type liveJPEG struct {
	generation uint32
	refs       atomic.Int32
	data       []byte
	header     textproto.MIMEHeader
	read       time.Duration
}

// Keep only small reusable buffers, owned by this decoder until idle.
func (group *liveDecoder) borrow(length int) *liveJPEG {
	var frame *liveJPEG
	select {
	case frame = <-group.free:
	default:
		frame = &liveJPEG{header: make(textproto.MIMEHeader)}
	}
	if cap(frame.data) < length {
		frame.data = make([]byte, (length+4095)&^4095)
	}
	frame.data = frame.data[:length]
	frame.refs.Store(1)
	return frame
}

func (group *liveDecoder) release(frame *liveJPEG) {
	if frame.refs.Add(-1) != 0 || cap(frame.data) > 512<<10 {
		return
	}
	select {
	case group.free <- frame:
	default:
	}
}

func (s *Server) liveMJPEG(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	sub, ok := s.gateway.ReservePreview(query.Get("source"))
	if !ok {
		fail(w, 409, "摄像机已移除或已达到会话上限")
		return
	}
	s.serveLiveMJPEG(w, r, sub, query.Get("quality") == "compact")
}

func (s *Server) serveLiveMJPEG(w http.ResponseWriter, r *http.Request, sub media.Subscriber, compact bool) {
	path, err := ffmpeginfo.Executable()
	if err != nil {
		sub.Stop()
		fail(w, http.StatusServiceUnavailable, "局域网 HTTP 预览需要安装 FFmpeg，或从可信 HTTPS 来源访问以启用浏览器 WebCodecs")
		return
	}
	viewer := &liveViewer{feedback: newPreviewFeedback(r, compact), next: make(chan *liveJPEG, 1)}
	decoder := s.joinLiveDecoder(sub, compact, viewer, path)
	if decoder == nil {
		sub.Stop()
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "预览名额已满，请选择已在预览的画质或稍后重试")
		return
	}
	defer s.leaveLiveDecoder(decoder, viewer)
	output := multipart.NewWriter(w)
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+output.Boundary())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-StreamBridge-Preview", "live")
	w.Header().Set("X-Preview-ID", viewer.feedback.id)
	maxFPS := previewMaxFPS
	if decoder.compact {
		maxFPS = compactPreviewMaxFPS
	}
	w.Header().Set(previewMaxFPSHeader, maxFPS)
	ctrl := http.NewResponseController(w)
	deadline := func(at time.Time) bool {
		err := ctrl.SetWriteDeadline(at)
		return err == nil || errors.Is(err, http.ErrNotSupported)
	}
	if !deadline(time.Now().Add(5*time.Second)) || ctrl.Flush() != nil || !deadline(time.Time{}) {
		return
	}
	var previous time.Time
	var write, read time.Duration
	header := make(textproto.MIMEHeader)
	writeFrame := func(frame *liveJPEG) bool {
		defer decoder.release(frame)
		if r.Context().Err() != nil || decoder.stopped.Load() {
			return false
		}
		if !decoder.source.CurrentGeneration(frame.generation) {
			return true
		}
		start := time.Now()
		if viewer.feedback.reduced.Load() {
			if start.Sub(previous) < viewer.feedback.minInterval {
				return true
			}
			setPreviewHeader(header, "X-Preview-Rate", "reduced")
		}
		if !deadline(start.Add(5 * time.Second)) {
			return false
		}
		if !previous.IsZero() {
			setPreviewHeader(header, "X-Frame-Gap-Ms", strconv.FormatInt(start.Sub(previous).Milliseconds(), 10))
			setPreviewHeader(header, "X-Previous-Write-Ms", strconv.FormatInt(write.Milliseconds(), 10))
			setPreviewHeader(header, "X-Previous-Read-Ms", strconv.FormatInt(read.Milliseconds(), 10))
		}
		header.Del("X-Decoder-Processing-Ms")
		header.Del("X-Decoder-Queue-Ms")
		for key, values := range frame.header {
			header[key] = values
		}
		part, err := output.CreatePart(header)
		if err != nil {
			return false
		}
		if n, err := part.Write(frame.data); err != nil || n != len(frame.data) || ctrl.Flush() != nil {
			return false
		}
		previous, write, read = start, time.Since(start), frame.read
		return deadline(time.Time{})
	}
	for {
		select {
		case <-r.Context().Done():
			if deadline(time.Now().Add(time.Second)) {
				_ = output.Close()
			}
			return
		case <-decoder.done:
			if deadline(time.Now().Add(time.Second)) {
				_ = output.Close()
			}
			return
		case frame := <-viewer.next:
			if !writeFrame(frame) {
				return
			}
		}
	}
}

func (s *Server) joinLiveDecoder(sub media.Subscriber, compact bool, viewer *liveViewer, path string) *liveDecoder {
	slots := &s.previewSlots
	slots.mu.Lock()
	defer slots.mu.Unlock()
	if slots.regular || slots.compares != 0 {
		return nil
	}
	total := 0
	var match *liveDecoder
	for group := range slots.live {
		total += len(group.viewers)
		if group.compact == compact && group.source.SameSource(sub) {
			match = group
		}
	}
	if total >= maxLiveViewers {
		return nil
	}
	if match != nil {
		if len(match.viewers) == 0 || match.stopped.Load() {
			return nil
		}
		match.extra = append(match.extra, sub)
		match.viewers[viewer] = struct{}{}
		return match
	}
	limit := 2
	if slots.snapshotDecoder {
		limit--
	}
	if len(slots.live) >= limit {
		return nil
	}
	if slots.live == nil {
		slots.live = make(map[*liveDecoder]struct{})
	}
	ctx, cancel := context.WithCancel(context.Background())
	group := &liveDecoder{
		free: make(chan *liveJPEG, 3), source: sub, compact: compact,
		viewers: map[*liveViewer]struct{}{viewer: {}},
		cancel:  cancel, done: make(chan struct{}),
	}
	slots.live[group] = struct{}{}
	sub.Start()
	go func() {
		filter := previewVideoFilter
		if compact {
			filter = compactPreviewFilter
		}
		var timing previewPipeTiming
		s.decodeMJPEG(ctx, cancel, path, filter, sub, &timing, func(stdout io.Reader, generation uint32) error {
			return group.publish(ctx, slots, stdout, &timing, generation)
		})
		group.stopped.Store(true)
		cancel()
		sub.Stop()
		slots.mu.Lock()
		delete(slots.live, group)
		close(group.done)
		slots.mu.Unlock()
	}()
	return group
}

func (s *Server) leaveLiveDecoder(group *liveDecoder, viewer *liveViewer) {
	slots := &s.previewSlots
	slots.mu.Lock()
	delete(group.viewers, viewer)
	select {
	case pending := <-viewer.next:
		group.release(pending)
	default:
	}
	if n := len(group.extra); n > 0 {
		spare := group.extra[n-1]
		group.extra[n-1] = media.Subscriber{}
		group.extra = group.extra[:n-1]
		slots.mu.Unlock()
		spare.Stop()
		return
	}
	group.cancel()
	slots.mu.Unlock()
	<-group.done
}

func (group *liveDecoder) publish(ctx context.Context, slots *previewSlots, source io.Reader, timing *previewPipeTiming, generation uint32) error {
	reader := multipart.NewReader(source, "ffmpeg")
	for ctx.Err() == nil {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		length, err := strconv.Atoi(strings.TrimSpace(part.Header.Get("Content-Length")))
		if err != nil || length <= 0 || length > maxPreviewJPEGBytes || !strings.EqualFold(part.Header.Get("Content-Type"), "image/jpeg") {
			return errors.New("invalid FFmpeg preview frame")
		}
		start := time.Now()
		frame := group.borrow(length)
		if _, err := io.ReadFull(part, frame.data); err != nil {
			group.release(frame)
			return err
		}
		var tail [1]byte
		if n, err := part.Read(tail[:]); n != 0 || err != io.EOF {
			group.release(frame)
			return errors.New("invalid FFmpeg preview frame length")
		}
		if !group.source.CurrentGeneration(generation) {
			group.release(frame)
			continue
		}
		frame.generation = generation
		frame.read = time.Since(start)
		setPreviewHeader(frame.header, "Content-Type", "image/jpeg")
		setPreviewHeader(frame.header, "Content-Length", strconv.Itoa(length))
		timing.snapshot(start, frame.header)
		slots.mu.Lock()
		for viewer := range group.viewers {
			select {
			case previous := <-viewer.next:
				group.release(previous)
			default:
			}
			frame.refs.Add(1)
			viewer.next <- frame
		}
		slots.mu.Unlock()
		group.release(frame)
	}
	return ctx.Err()
}
