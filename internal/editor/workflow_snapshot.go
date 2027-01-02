package editor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"streambridge/internal/app"
)

const (
	workflowSnapshotAction = "snapshot"
	workflowSnapshotPath   = "/api/workflow/snapshot"
	workflowSnapshotTTL    = 2 * time.Minute
	workflowSnapshotCount  = 8
	workflowSnapshotBytes  = 16 << 20
)

func decodeWorkflowSnapshot(payload []byte) (string, bool) {
	var command struct {
		Source string `json:"source"`
	}
	if !uniqueWorkflowFields(payload, map[string]bool{"source": true}) || decodeWorkflowPayload(payload, &command) != nil {
		return "", false
	}
	return command.Source, validStreamGrant(command.Source)
}

type workflowSnapshot struct {
	id      string
	expires time.Time
	image   []byte
}

// Process-local receipts keep the JPEG separate from the workflow audit log.
// The single expiry timer is active only while images are cached.
type workflowSnapshotStore struct {
	mu      sync.Mutex
	readMu  sync.Mutex
	timer   *time.Timer
	closed  bool
	records []workflowSnapshot
	bytes   int
}

func (store *workflowSnapshotStore) trim(count int) {
	for _, record := range store.records[:count] {
		store.bytes -= len(record.image)
	}
	keep := copy(store.records, store.records[count:])
	clear(store.records[keep:])
	store.records = store.records[:keep]
}

func (store *workflowSnapshotStore) prune(now time.Time) {
	n := 0
	for _, record := range store.records {
		if now.Before(record.expires) {
			break
		}
		n++
	}
	store.trim(n)
}

func (store *workflowSnapshotStore) expire() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.timer = nil
	store.prune(time.Now())
	store.schedule()
}

func (store *workflowSnapshotStore) schedule() {
	if store.timer == nil && len(store.records) != 0 {
		store.timer = time.AfterFunc(time.Until(store.records[0].expires), store.expire)
	}
}

func (store *workflowSnapshotStore) add(image []byte) string {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.closed || len(image) == 0 || len(image) > maxPreviewJPEGBytes {
		return ""
	}
	now := time.Now()
	store.prune(now)
	for len(store.records) >= workflowSnapshotCount || store.bytes+len(image) > workflowSnapshotBytes {
		store.trim(1)
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	// Charge the stored length, not the growable decoder buffer's capacity.
	detached := make([]byte, len(image))
	copy(detached, image)
	store.records = append(store.records, workflowSnapshot{id: id, expires: now.Add(workflowSnapshotTTL), image: detached})
	store.bytes += len(detached)
	store.schedule()
	return id
}

func (store *workflowSnapshotStore) get(id string, now time.Time) []byte {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.prune(now)
	for _, record := range store.records {
		if record.id == id {
			return record.image
		}
	}
	return nil
}

func (store *workflowSnapshotStore) close() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.closed = true
	if store.timer != nil {
		store.timer.Stop()
		store.timer = nil
	}
	store.records = nil
	store.bytes = 0
}

var (
	errWorkflowSnapshotBusy    = errors.New("截图解码资源正在使用")
	errWorkflowSnapshotSource  = errors.New("截图来源不可用或达到会话上限")
	errWorkflowSnapshotTimeout = errors.New("截图等待可解码关键帧超时")
	errWorkflowSnapshotChanged = errors.New("截图时画面已更新，请重新触发")
	errWorkflowSnapshotDecode  = errors.New("截图需要 FFmpeg 且输入需能解码")
)

func (s *Server) captureWorkflowSnapshot(ctx context.Context, stream string) (string, error) {
	if s.gateway == nil {
		return "", errWorkflowSnapshotSource
	}
	release, path, err := s.reserveLiveSnapshot()
	if err != nil {
		return "", err
	}
	defer release()
	if ctx.Err() != nil {
		return "", errWorkflowSnapshotTimeout
	}
	sub, ok := s.gateway.Units(stream)
	if !ok {
		return "", errWorkflowSnapshotSource
	}
	defer sub.Stop()
	for frame := range sub.Frames(ctx) {
		if frame.Unit == nil || !frame.Random || !frame.Unit.IsVideo() || frame.Unit.Placeholder {
			continue
		}
		image, err := s.decodeLiveSnapshot(ctx, path, frame)
		if ctx.Err() != nil {
			return "", errWorkflowSnapshotTimeout
		}
		if !s.gateway.CurrentSnapshotUnits(stream, sub, frame.Generation()) {
			return "", errWorkflowSnapshotChanged
		}
		if err != nil {
			return "", errWorkflowSnapshotDecode
		}
		if id := s.workflowSnapshots.add(image); id != "" {
			return id, nil
		}
		return "", errWorkflowSnapshotSource
	}
	if ctx.Err() != nil {
		return "", errWorkflowSnapshotTimeout
	}
	return "", errWorkflowSnapshotSource
}

func (s *Server) readWorkflowSnapshot(w http.ResponseWriter, r *http.Request) {
	if app.Lite {
		fail(w, http.StatusNotFound, "工作流截图不可用")
		return
	}
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "请使用 GET 下载截图")
		return
	}
	if len(r.URL.RawQuery) > 256 {
		fail(w, http.StatusBadRequest, "请检查截图回执")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	ids := query["receipt"]
	if err != nil || len(query) != 1 || len(ids) != 1 || len(ids[0]) != 32 {
		fail(w, http.StatusBadRequest, "请检查截图回执")
		return
	}
	id := ids[0]
	if _, err := hex.DecodeString(id); err != nil {
		fail(w, http.StatusBadRequest, "请检查截图回执")
		return
	}
	if !s.workflowSnapshots.readMu.TryLock() {
		historySnapshotBusy(w)
		return
	}
	defer s.workflowSnapshots.readMu.Unlock()
	image := s.workflowSnapshots.get(id, time.Now())
	if image == nil {
		fail(w, http.StatusNotFound, "截图已过期或不可用")
		return
	}
	ctrl := http.NewResponseController(w)
	defer ctrl.SetWriteDeadline(time.Time{})
	if err := ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-workflow.jpg")
	w.Header().Set("Content-Length", strconv.Itoa(len(image)))
	_, _ = w.Write(image)
}
