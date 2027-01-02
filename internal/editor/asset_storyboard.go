//go:build !lite && !liteweb

package editor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"sync"
	"time"

	"streambridge/internal/assets"
)

const (
	assetStoryboardTimeout  = 12 * time.Second
	assetStoryboardTTL      = 5 * time.Minute
	assetStoryboardEntries  = 8
	assetStoryboardBytes    = 1 << 20
	assetStoryboardMaxReply = 384 << 10
)

var storyboardSlot sync.Mutex

type assetStoryboardEntry struct {
	key     assets.StoryboardKey
	data    json.RawMessage
	expires time.Time
}

// The cache owns only validated JSON and one idle expiry timer. No raw asset,
// decoder, worker, filename or descriptor is retained by an entry.
type assetStoryboardCache struct {
	mu      sync.Mutex
	entries []assetStoryboardEntry
	bytes   int
	timer   *time.Timer
	closed  bool
}

func (c *assetStoryboardCache) lookup(key assets.StoryboardKey, now time.Time) json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire(now)
	for i, entry := range c.entries {
		if entry.key == key {
			copy(c.entries[i:], c.entries[i+1:])
			c.entries[len(c.entries)-1] = entry
			return entry.data
		}
	}
	return nil
}

func (c *assetStoryboardCache) put(key assets.StoryboardKey, data json.RawMessage, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(data) == 0 || len(data) > assetStoryboardMaxReply {
		return
	}
	c.expire(now)
	for i, entry := range c.entries {
		if entry.key == key {
			c.drop(i)
			break
		}
	}
	for len(c.entries) == assetStoryboardEntries || c.bytes+len(data) > assetStoryboardBytes {
		c.drop(0)
	}
	c.entries = append(c.entries, assetStoryboardEntry{key, data, now.Add(assetStoryboardTTL)})
	c.bytes += len(data)
	c.scheduleExpiry()
}

func (c *assetStoryboardCache) drop(index int) {
	c.bytes -= len(c.entries[index].data)
	c.entries = slices.Delete(c.entries, index, index+1)
	if len(c.entries) == 0 {
		c.entries = nil
	}
}

func (c *assetStoryboardCache) expire(now time.Time) {
	for index := len(c.entries) - 1; index >= 0; index-- {
		if !now.Before(c.entries[index].expires) {
			c.drop(index)
		}
	}
}

// Caller holds mu. An earlier timer may fire after an entry is removed,
// whereupon it schedules just the next deadline that actually remains.
func (c *assetStoryboardCache) scheduleExpiry() {
	if c.timer != nil || len(c.entries) == 0 {
		return
	}
	next := c.entries[0].expires
	for _, entry := range c.entries[1:] {
		if entry.expires.Before(next) {
			next = entry.expires
		}
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(next), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.timer == timer {
			c.timer = nil
			c.expire(time.Now())
			c.scheduleExpiry()
		}
	})
	c.timer = timer
}

func (c *assetStoryboardCache) clear(close bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = c.closed || close
	c.entries, c.bytes = nil, 0
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

func (s *Server) assetStoryboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, http.StatusMethodNotAllowed, "请使用 POST 获取素材图带")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || contentType != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 素材图带请求")
		return
	}
	var input struct {
		File   string `json:"file"`
		Action string `json:"action"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
		!(input.Action == "" && input.File != "" || input.Action == "clear" && input.File == "") {
		fail(w, http.StatusBadRequest, "请提供一个素材文件名，或清空图带缓存")
		return
	}
	if !storyboardSlot.TryLock() {
		assetFailure(w, assets.Metadata{}, assets.ErrBusy)
		return
	}
	defer storyboardSlot.Unlock()
	controller := http.NewResponseController(w)
	if input.Action == "clear" {
		_ = controller.SetWriteDeadline(time.Now().Add(3 * time.Second))
		s.storyboards.clear(false)
		respond(w, http.StatusOK, map[string]bool{"cleared": true})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), assetStoryboardTimeout)
	defer cancel()
	_ = controller.SetWriteDeadline(time.Now().Add(assetStoryboardTimeout + 3*time.Second))
	data, reused, err := s.loadAssetStoryboard(ctx, cancel, input.File)
	switch {
	case r.Context().Err() != nil:
		assetFailure(w, assets.Metadata{}, r.Context().Err())
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		fail(w, http.StatusGatewayTimeout, "生成图带超过 12 秒，请检查素材或选择较短的文件")
	case ctx.Err() != nil:
		w.Header().Set("Retry-After", "2")
		fail(w, http.StatusTooManyRequests, "已让出处理资源给直播，请稍后重试")
	case errors.Is(err, assets.ErrStoryboardUnavailable):
		fail(w, http.StatusServiceUnavailable, "生成缩略图需要本地 FFmpeg")
	case errors.Is(err, assets.ErrType):
		fail(w, http.StatusUnprocessableEntity, "图带支持 PNG、JPEG、MP4、MKV 和 TS")
	case errors.Is(err, assets.ErrProbeFailed):
		fail(w, http.StatusUnprocessableEntity, "无法读取关键帧或生成缩略图，请检查素材和 FFmpeg")
	case err != nil:
		assetFailure(w, assets.Metadata{}, err)
	default:
		_ = controller.SetWriteDeadline(time.Now().Add(3 * time.Second))
		respond(w, http.StatusOK, struct {
			Storyboard json.RawMessage `json:"storyboard"`
			Reused     bool            `json:"reused"`
		}{data, reused})
	}
}

func (s *Server) loadAssetStoryboard(ctx context.Context, cancel context.CancelFunc, filename string) (json.RawMessage, bool, error) {
	catalog, err := assets.FromEnvironment()
	if err != nil {
		return nil, false, err
	}
	defer catalog.Close()
	key, rev, err := catalog.StoryboardFingerprint(ctx, filename)
	if err != nil {
		return nil, false, err
	}
	if data := s.storyboards.lookup(key, time.Now()); data != nil {
		return data, true, catalog.CheckRevision(rev)
	}
	if !optimizations.TryLock() {
		return nil, false, assets.ErrBusy
	}
	defer optimizations.Unlock()
	release, admitted := s.gateway.ReserveBackgroundEncoding(cancel)
	if !admitted {
		return nil, false, assets.ErrBusy
	}
	defer release()
	strip, err := catalog.BuildStoryboard(ctx, key, rev)
	if err != nil {
		return nil, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	data, err := json.Marshal(strip)
	if err != nil || len(data) > assetStoryboardMaxReply-64 {
		return nil, false, assets.ErrInvalid
	}
	s.storyboards.put(key, data, time.Now())
	return data, false, nil
}
