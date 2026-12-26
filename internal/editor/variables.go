package editor

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
)

const (
	variablePrincipal    = "editor"
	variableNamespace    = "web"
	variableRequestLimit = 8 << 10
)

type variableCommand struct {
	Operation        string                  `json:"operation"`
	Namespace        string                  `json:"namespace"`
	Key              string                  `json:"key"`
	Type             automation.VariableType `json:"type,omitempty"`
	Value            json.RawMessage         `json:"value,omitempty"`
	TTLSeconds       *int64                  `json:"ttl_seconds,omitempty"`
	ExpectedRevision *uint64                 `json:"expected_revision,omitempty"`
	Delta            *int64                  `json:"delta,omitempty"`
}

type variableView struct {
	Type      automation.VariableType `json:"type"`
	Value     json.RawMessage         `json:"value"`
	ValueJSON string                  `json:"value_json"`
	Revision  uint64                  `json:"revision"`
	ExpiresAt time.Time               `json:"expires_at"`
}

type variableHistoryValue struct {
	Type      automation.VariableType `json:"type"`
	Value     json.RawMessage         `json:"value"`
	ValueJSON string                  `json:"value_json"`
}

type variableChangeView struct {
	Revision     uint64                       `json:"revision"`
	Namespace    string                       `json:"namespace"`
	Key          string                       `json:"key"`
	Operation    automation.VariableOperation `json:"operation"`
	At           time.Time                    `json:"at"`
	Value        *variableHistoryValue        `json:"value,omitempty"`
	ExpiresAt    time.Time                    `json:"expires_at,omitempty,omitzero"`
	ValueOmitted bool                         `json:"value_omitted,omitempty"`
}

func variableViewOf(value automation.Variable) variableView {
	return variableView{Type: value.Type, Value: value.JSON, ValueJSON: string(value.JSON), Revision: value.Revision, ExpiresAt: value.ExpiresAt}
}

func variableHistoryOf(change automation.VariableChange) variableChangeView {
	result := variableChangeView{
		Revision: change.Revision, Namespace: change.Namespace, Key: change.Key,
		Operation: change.Operation, At: change.At, ExpiresAt: change.ExpiresAt,
		ValueOmitted: change.ValueOmitted,
	}
	if change.Value != nil {
		result.Value = &variableHistoryValue{Type: change.Value.Type, Value: change.Value.JSON, ValueJSON: string(change.Value.JSON)}
	}
	return result
}

func (s *Server) variables(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.code)) != 1 {
		fail(w, http.StatusUnauthorized, "编辑码无效")
		return
	}
	originAllowed := sameOrigin(r)
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Method == http.MethodGet && r.Header.Get("Origin") == "" &&
		(site == "" || site == "same-origin" || site == "none") {
		originAllowed = true
	}
	if !originAllowed || site != "" && site != "same-origin" && site != "none" {
		fail(w, http.StatusForbidden, "仅允许工作台同源访问")
		return
	}
	if app.Lite {
		fail(w, http.StatusNotImplemented, "变量中心需要标准版")
		return
	}
	if r.URL.Path != "/api/variables" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		fail(w, http.StatusMethodNotAllowed, "请使用 GET 或 POST")
		return
	}
	store, err := s.variableStoreForEditor()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "变量服务暂不可用")
		return
	}
	if r.Method == http.MethodGet {
		s.getVariables(w, r, store)
		return
	}
	s.mutateVariables(w, r, store)
}

func (s *Server) variableStoreForEditor() (*automation.Variables, error) {
	s.variableMu.Lock()
	defer s.variableMu.Unlock()
	if s.variableStore != nil {
		return s.variableStore, nil
	}
	store, err := newVariables()
	if err != nil {
		return nil, err
	}
	if s.variablePersist {
		if err := s.enableVariablePersistence(store); err != nil {
			return nil, err
		}
	}
	s.variableStore = store
	return store, nil
}

func newVariables() (*automation.Variables, error) {
	return automation.NewVariables(automation.VariableLimits{
		Limits: automation.Limits{
			MaxEntries:    2048,
			MaxEntryBytes: 4 << 10,
			MaxBytes:      1 << 20,
		},
		MaxNamespaces:  1,
		MaxGrants:      1,
		MaxTTL:         24 * time.Hour,
		HistoryEntries: 128,
		HistoryBytes:   128 << 10,
		HistoryTTL:     24 * time.Hour,
	}, map[string]map[string]automation.VariablePermission{
		variableNamespace: {variablePrincipal: automation.VariableReadWrite},
	}, nil)
}

func (s *Server) getVariables(w http.ResponseWriter, r *http.Request, store *automation.Variables) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, http.StatusBadRequest, "请检查变量查询字段")
		return
	}
	for name, values := range query {
		if name != "namespace" && name != "key" && name != "after" || len(values) != 1 {
			fail(w, http.StatusBadRequest, "请检查变量查询字段")
			return
		}
	}
	namespace := query.Get("namespace")
	if namespace == "" {
		namespace = variableNamespace
	}
	key := query.Get("key")
	if query.Has("key") && key == "" {
		fail(w, http.StatusBadRequest, "变量名不能为空")
		return
	}
	if key != "" {
		if query.Has("after") {
			fail(w, http.StatusBadRequest, "变量读取不能同时包含历史游标")
			return
		}
		value, ok, err := store.Get(variablePrincipal, namespace, key)
		if err != nil {
			variableError(w, err)
			return
		}
		if !ok {
			fail(w, http.StatusNotFound, "变量不存在或已过期")
			return
		}
		respond(w, http.StatusOK, map[string]variableView{"variable": variableViewOf(value)})
		return
	}
	var after uint64
	if query.Has("after") {
		parsed, err := strconv.ParseUint(query.Get("after"), 10, 64)
		if err != nil {
			fail(w, http.StatusBadRequest, "历史游标必须是无符号整数")
			return
		}
		after = parsed
	}
	changes, err := store.History(variablePrincipal, namespace, after)
	if err != nil {
		variableError(w, err)
		return
	}
	if changes == nil {
		changes = []automation.VariableChange{}
	}
	views := make([]variableChangeView, len(changes))
	for index, change := range changes {
		views[index] = variableHistoryOf(change)
	}
	respond(w, http.StatusOK, map[string][]variableChangeView{"changes": views})
}

func (s *Server) mutateVariables(w http.ResponseWriter, r *http.Request, store *automation.Variables) {
	s.variableMutationMu.Lock()
	defer s.variableMutationMu.Unlock()
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 提交")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, variableRequestLimit))
	decoder.DisallowUnknownFields()
	var command variableCommand
	if err := decoder.Decode(&command); err != nil {
		variableDecodeError(w, err)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		variableDecodeError(w, err)
		return
	}
	namespace := command.Namespace
	if namespace == "" {
		namespace = variableNamespace
	}
	if namespace != variableNamespace {
		fail(w, http.StatusForbidden, "命名空间权限不足")
		return
	}
	if command.Key == "" {
		fail(w, http.StatusBadRequest, "变量名不能为空")
		return
	}
	ttl, ttlErr := variableTTL(command.TTLSeconds)
	switch command.Operation {
	case "set":
		if command.ExpectedRevision != nil || command.Delta != nil || command.Type == "" || command.Value == nil || ttlErr != nil {
			fail(w, http.StatusBadRequest, "请检查 set 操作的类型、JSON 值和 ttl_seconds")
			return
		}
		value, err := store.Set(variablePrincipal, namespace, command.Key, automation.VariableValue{Type: command.Type, JSON: command.Value}, ttl)
		if err != nil {
			variableError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]any{"variable": variableViewOf(value), "overlay": s.updateVariableOverlay(namespace, command.Key, value.JSON, false)})
	case "compare_and_swap":
		if command.ExpectedRevision == nil || command.Delta != nil || command.Type == "" || command.Value == nil || ttlErr != nil {
			fail(w, http.StatusBadRequest, "请检查 compare_and_swap 的 revision、类型、JSON 值和 ttl_seconds")
			return
		}
		value, swapped, err := store.CompareAndSwap(variablePrincipal, namespace, command.Key, *command.ExpectedRevision, automation.VariableValue{Type: command.Type, JSON: command.Value}, ttl)
		if err != nil {
			variableError(w, err)
			return
		}
		if !swapped {
			respond(w, http.StatusConflict, map[string]bool{"swapped": false})
			return
		}
		respond(w, http.StatusOK, map[string]any{"swapped": true, "variable": variableViewOf(value), "overlay": s.updateVariableOverlay(namespace, command.Key, value.JSON, false)})
	case "increment":
		if command.Type != "" || command.Value != nil || command.ExpectedRevision != nil || command.Delta == nil || ttlErr != nil {
			fail(w, http.StatusBadRequest, "请检查 increment 的 delta 和 ttl_seconds")
			return
		}
		value, err := store.Increment(variablePrincipal, namespace, command.Key, *command.Delta, ttl)
		if err != nil {
			variableError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]any{"variable": variableViewOf(value), "overlay": s.updateVariableOverlay(namespace, command.Key, value.JSON, false)})
	case "delete":
		if command.Type != "" || command.Value != nil || command.TTLSeconds != nil || command.ExpectedRevision != nil || command.Delta != nil {
			fail(w, http.StatusBadRequest, "delete 操作仅接受 namespace 和 key")
			return
		}
		deleted, err := store.Delete(variablePrincipal, namespace, command.Key)
		if err != nil {
			variableError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]any{"deleted": deleted, "overlay": s.updateVariableOverlay(namespace, command.Key, json.RawMessage("null"), true)})
	default:
		fail(w, http.StatusBadRequest, "不支持的变量操作")
	}
}

func (s *Server) updateVariableOverlay(namespace, key string, value json.RawMessage, remove bool) map[string]any {
	if s.gateway == nil {
		return map[string]any{"files_updated": 0}
	}
	updated, err := s.gateway.UpdateVariableOverlay(namespace, key, value)
	if err == nil && updated > 0 {
		s.trackVariableOverlay(namespace, key, string(value), remove)
	}
	result := map[string]any{"files_updated": updated}
	if err != nil {
		result["error"] = "部分动态叠加素材未更新，请检查素材目录和运行状态"
	}
	return result
}

// A single on-demand watcher clears only variables that expire, allowing a
// bound drawtext asset to hide stale values without a timer per variable.
func (s *Server) trackVariableOverlay(namespace, key, value string, remove bool) {
	s.variableMu.Lock()
	if remove {
		delete(s.variableWatch, namespace+":"+key)
		s.variableMu.Unlock()
		return
	}
	if s.variableRoot == nil || s.variableStore == nil || s.gateway == nil {
		s.variableMu.Unlock()
		return
	}
	if s.variableWatch == nil {
		s.variableWatch = make(map[string]string)
	}
	binding := namespace + ":" + key
	s.variableWatch[binding] = value
	if s.variableStop != nil {
		s.variableMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.variableRoot)
	s.variableStop = cancel
	done := make(chan struct{})
	s.variableDone = done
	store, gateway := s.variableStore, s.gateway
	s.variableMu.Unlock()
	go func() {
		defer close(done)
		s.watchVariableOverlays(ctx, store, gateway, done)
	}()
}

func (s *Server) watchVariableOverlays(ctx context.Context, store *automation.Variables, gateway *app.Gateway, done chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.variableMu.Lock()
		if len(s.variableWatch) == 0 && s.variableDone == done {
			s.variableStop()
			s.variableStop = nil
			s.variableDone = nil
			s.variableWatch = nil
			s.variableMu.Unlock()
			return
		}
		bindings := make(map[string]string, len(s.variableWatch))
		for key, value := range s.variableWatch {
			bindings[key] = value
		}
		s.variableMu.Unlock()
		for binding, previous := range bindings {
			namespace, key, ok := strings.Cut(binding, ":")
			if !ok {
				continue
			}
			s.variableMutationMu.Lock()
			s.variableMu.Lock()
			current, exists := s.variableWatch[binding]
			s.variableMu.Unlock()
			if !exists || current != previous {
				s.variableMutationMu.Unlock()
				continue
			}
			value, found, err := store.Get(variablePrincipal, namespace, key)
			if err != nil || found && string(value.JSON) == previous {
				s.variableMutationMu.Unlock()
				continue
			}
			payload := json.RawMessage("null")
			if found {
				payload = value.JSON
			}
			if _, err := gateway.UpdateVariableOverlay(namespace, key, payload); err != nil {
				s.variableMutationMu.Unlock()
				continue
			}
			s.variableMu.Lock()
			if current, exists := s.variableWatch[binding]; exists && current == previous {
				if found {
					s.variableWatch[binding] = string(payload)
				} else {
					delete(s.variableWatch, binding)
				}
			}
			s.variableMu.Unlock()
			s.variableMutationMu.Unlock()
		}
	}
}

func variableTTL(seconds *int64) (time.Duration, error) {
	if seconds == nil || *seconds < 1 || *seconds > int64((24*time.Hour)/time.Second) {
		return 0, automation.ErrVariableTTL
	}
	return time.Duration(*seconds) * time.Second, nil
}

func variableDecodeError(w http.ResponseWriter, err error) {
	var sizeErr *http.MaxBytesError
	if errors.As(err, &sizeErr) {
		fail(w, http.StatusRequestEntityTooLarge, "变量请求超过 8 KiB 限制")
		return
	}
	fail(w, http.StatusBadRequest, "请检查变量 JSON 字段和请求大小")
}

func variableError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errVariablePersistence):
		fail(w, http.StatusServiceUnavailable, "无法保存变量快照，请检查配置目录权限")
	case errors.Is(err, automation.ErrVariablePermission):
		fail(w, http.StatusForbidden, "命名空间权限不足")
	case errors.Is(err, automation.ErrInvalidKey):
		fail(w, http.StatusBadRequest, "变量名无效")
	case errors.Is(err, automation.ErrVariableTTL), errors.Is(err, automation.ErrVariableJSON), errors.Is(err, automation.ErrVariableType), errors.Is(err, automation.ErrVariableInteger), errors.Is(err, automation.ErrVariableOverflow), errors.Is(err, automation.ErrVariableRevision):
		fail(w, http.StatusUnprocessableEntity, "变量类型、JSON 值、整数范围或有效期无效")
	case errors.Is(err, automation.ErrEntryTooLarge):
		fail(w, http.StatusRequestEntityTooLarge, "变量超过单值字节限制")
	case errors.Is(err, automation.ErrEntryLimit), errors.Is(err, automation.ErrByteLimit):
		fail(w, http.StatusTooManyRequests, "变量存储已达到容量限制")
	default:
		fail(w, http.StatusConflict, "变量操作未能应用")
	}
}
