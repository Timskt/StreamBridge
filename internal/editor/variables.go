package editor

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const (
	variablePrincipal     = "editor"
	variableNamespace     = "web"
	variableWorkflow      = "workflow"
	variableWorkflowState = "workflow-state"
	variableRequestLimit  = 8 << 10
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
	Capacity         *int                    `json:"capacity,omitempty"`
	WindowSeconds    *int                    `json:"window_seconds,omitempty"`
	Enabled          *bool                   `json:"enabled,omitempty"`
}

type variableView struct {
	RevisionText string                          `json:"revision_text"`
	Type         automation.VariableType         `json:"type"`
	Value        json.RawMessage                 `json:"value"`
	ValueJSON    string                          `json:"value_json"`
	Revision     uint64                          `json:"revision"`
	ExpiresAt    time.Time                       `json:"expires_at"`
	Window       *automation.VariableWindowStats `json:"window,omitempty"`
}

type variableHistoryValue struct {
	Type      automation.VariableType `json:"type"`
	Value     json.RawMessage         `json:"value"`
	ValueJSON string                  `json:"value_json"`
}

type variableChangeView struct {
	Sequence     string                       `json:"sequence,omitempty"`
	RevisionText string                       `json:"revision_text"`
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
	return variableView{
		RevisionText: strconv.FormatUint(value.Revision, 10), Type: value.Type, Value: value.JSON, ValueJSON: string(value.JSON),
		Revision: value.Revision, ExpiresAt: value.ExpiresAt, Window: value.WindowStats(time.Now()),
	}
}

func variableHistoryOf(change automation.VariableChange) variableChangeView {
	result := variableChangeView{
		Revision: change.Revision, RevisionText: strconv.FormatUint(change.Revision, 10), Namespace: change.Namespace, Key: change.Key,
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
	s.variableAPI(w, r, nil)
}

func (s *Server) variableAPI(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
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
		if account != nil {
			q, err := url.ParseQuery(r.URL.RawQuery)
			key := defaultVariableNamespace(q.Get("namespace")) + ":" + q.Get("key")
			if err != nil || !validVariableQuery(q, "namespace", "key") || q.Has("view") || strings.Contains(q.Get("namespace"), ":") || !slices.Contains(account.Read, key) {
				fail(w, http.StatusForbidden, "此账号无权读取该变量")
				return
			}
		}
		s.getVariables(w, r, store)
		return
	}
	s.mutateVariables(w, r, store, account)
}

func (s *Server) variableStoreForEditor() (*automation.Variables, error) {
	s.variableMu.Lock()
	defer s.variableMu.Unlock()
	if s.variablePersistErr != nil {
		return nil, s.variablePersistErr
	}
	if s.variableStore != nil {
		return s.variableStore, nil
	}
	store, err := newVariables(s.variableScopes...)
	if err != nil {
		return nil, err
	}
	s.variableStore = store
	return store, nil
}

func newVariables(custom ...string) (*automation.Variables, error) {
	namespaces := make(map[string]map[string]automation.VariablePermission)
	for _, namespace := range config.VariableScopes(custom).All() {
		namespaces[namespace] = map[string]automation.VariablePermission{
			variablePrincipal:     automation.VariableReadWrite,
			variableWorkflow:      automation.VariableWrite,
			variableWorkflowState: automation.VariableReadWrite,
		}
	}
	return automation.NewVariables(variableLimits(len(namespaces)), namespaces, nil)
}

func variableLimits(count int) automation.VariableLimits {
	return automation.VariableLimits{
		Limits: automation.Limits{
			MaxEntries:    2048,
			MaxEntryBytes: 4 << 10,
			MaxBytes:      1 << 20,
		},
		MaxNamespaces:  count,
		MaxGrants:      3 * count,
		MaxTTL:         24 * time.Hour,
		HistoryEntries: 128,
		HistoryBytes:   128 << 10,
		HistoryTTL:     24 * time.Hour,
	}
}

func (s *Server) getVariables(w http.ResponseWriter, r *http.Request, store *automation.Variables) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, http.StatusBadRequest, "请检查变量查询字段")
		return
	}
	namespace := defaultVariableNamespace(query.Get("namespace"))
	if query.Get("view") != "references" && !s.availableScopes().Includes(namespace) {
		variableError(w, automation.ErrVariablePermission)
		return
	}
	switch query.Get("view") {
	case "namespaces":
		if !validVariableQuery(query) {
			fail(w, http.StatusBadRequest, "请检查命名空间查询字段")
			return
		}
		s.variableNamespaces(w, store)
		return
	case "keys":
		if !validVariableQuery(query, "namespace", "prefix", "preview") || query.Has("preview") && query.Get("preview") != "1" {
			fail(w, http.StatusBadRequest, "请检查变量列表查询字段")
			return
		}
		list := store.Keys
		if query.Get("preview") == "1" {
			list = store.KeysWithPreview
		}
		keys, err := list(variablePrincipal, namespace, query.Get("prefix"))
		if err != nil {
			variableError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string][]automation.VariableKey{"keys": keys})
		return
	case "references":
		if !validVariableQuery(query, "namespace", "key") || !s.availableScopes().Includes(namespace) || !validVariableGrant(namespace+":"+query.Get("key")) {
			fail(w, http.StatusBadRequest, "请检查变量引用查询字段")
			return
		}
		s.variableReferences(w, namespace, query.Get("key"))
		return
	case "changes":
		s.observeVariables(w, r, store, namespace, query)
		return
	}
	if query.Has("view") || !validVariableQuery(query, "namespace", "key", "after") {
		fail(w, http.StatusBadRequest, "请检查变量查询字段")
		return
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

type variableWorkflowReference struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	NodeID string `json:"node_id"`
	Access string `json:"access"`
}

func (s *Server) variableReferences(w http.ResponseWriter, namespace, key string) {
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	s.workflowMu.Unlock()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	refs := make([]variableWorkflowReference, 0)
	for _, graph := range state.Current.Graphs {
		if program := state.programs[graph.ID]; program != nil && program.boundNodes != nil {
			graph.Nodes = program.boundNodes
		}
		for _, node := range graph.Nodes {
			if spec := node.Hysteresis; spec != nil && spec.Namespace == namespace && spec.Key == key {
				refs = append(refs, variableWorkflowReference{ID: graph.ID, Name: graph.Name, NodeID: node.ID, Access: "read_write"})
				continue
			}
			if node.Action != "set_variable" && node.Action != workflowCollectionAction || len(node.Payload) == 0 {
				continue
			}
			command, valid := workflowVariableDestination(node)
			if valid && defaultVariableNamespace(command.Namespace) == namespace && command.Key == key {
				access := "write"
				if node.Action == workflowCollectionAction {
					access = "read_write"
				}
				refs = append(refs, variableWorkflowReference{ID: graph.ID, Name: graph.Name, NodeID: node.ID, Access: access})
			}
		}
	}
	respond(w, http.StatusOK, map[string][]variableWorkflowReference{"workflows": refs})
}

func (s *Server) mutateVariables(w http.ResponseWriter, r *http.Request, store *automation.Variables, account *monitorAccount) {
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
	namespace := defaultVariableNamespace(command.Namespace)
	operation := automation.VariableOperation(command.Operation)
	if !operation.IsCollection() && (command.Capacity != nil || command.WindowSeconds != nil) {
		fail(w, http.StatusBadRequest, "此操作不接受容量或时间窗口参数")
		return
	}
	if command.Operation == "history_persistence" {
		if account != nil {
			fail(w, http.StatusForbidden, "仅工作台编辑账号可调整历史留存")
			return
		}
		if command.Namespace == "" || command.Enabled == nil || command.Key != "" || command.Type != "" || command.Value != nil || command.TTLSeconds != nil || command.ExpectedRevision != nil || command.Delta != nil {
			fail(w, http.StatusBadRequest, "历史留存仅接受明确的 namespace 和 enabled")
			return
		}
		s.variableMutationMu.Lock()
		err := r.Context().Err()
		if !s.availableScopes().Includes(namespace) {
			err = automation.ErrVariablePermission
		}
		if err == nil {
			err = store.SetHistoryPersistence(variablePrincipal, namespace, *command.Enabled)
		}
		s.variableMutationMu.Unlock()
		if r.Context().Err() != nil {
			return
		}
		if err != nil {
			variableError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]any{"namespace": namespace, "history_persistent": *command.Enabled})
		return
	}
	if command.Enabled != nil {
		fail(w, http.StatusBadRequest, "此变量操作不接受 enabled")
		return
	}
	if account != nil {
		grant := namespace + ":" + command.Key
		// Read-modify-write operations reveal existing values.
		if strings.Contains(namespace, ":") || !slices.Contains(account.Write, grant) || (command.Operation != "set" && !slices.Contains(account.Read, grant)) {
			fail(w, http.StatusForbidden, "此账号无权执行该变量操作")
			return
		}
	}
	if command.Key == "" {
		fail(w, http.StatusBadRequest, "变量名不能为空")
		return
	}
	ttl, ttlErr := variableTTL(command.TTLSeconds)
	mutation := automation.VariableMutation{
		Operation: operation, Principal: variablePrincipal,
		Namespace: namespace, Key: command.Key, TTL: ttl,
		Value: automation.VariableValue{Type: command.Type, JSON: command.Value},
	}
	switch mutation.Operation {
	case automation.VariableChangeSet:
		if command.ExpectedRevision != nil || command.Delta != nil || command.Type == "" || command.Value == nil || ttlErr != nil {
			fail(w, http.StatusBadRequest, "请检查 set 操作的类型、JSON 值和 ttl_seconds")
			return
		}
	case automation.VariableChangeCAS:
		if command.ExpectedRevision == nil || command.Delta != nil || command.Type == "" || command.Value == nil || ttlErr != nil {
			fail(w, http.StatusBadRequest, "请检查 compare_and_swap 的 revision、类型、JSON 值和 ttl_seconds")
			return
		}
		mutation.ExpectedRevision = *command.ExpectedRevision
	case automation.VariableChangeIncrement:
		if command.Type != "" || command.Value != nil || command.ExpectedRevision != nil || command.Delta == nil || ttlErr != nil {
			fail(w, http.StatusBadRequest, "请检查 increment 的 delta 和 ttl_seconds")
			return
		}
		mutation.Delta = *command.Delta
	case automation.VariableChangeDelete:
		if command.Type != "" || command.Value != nil || command.TTLSeconds != nil || command.ExpectedRevision != nil || command.Delta != nil {
			fail(w, http.StatusBadRequest, "delete 操作仅接受 namespace 和 key")
			return
		}
	default:
		if !operation.IsCollection() {
			fail(w, http.StatusBadRequest, "不支持的变量操作")
			return
		}
		if command.Delta != nil || ttlErr != nil || !collectionLimits(&mutation, command.Capacity, command.WindowSeconds) {
			fail(w, http.StatusBadRequest, "请检查集合操作的容量、时间窗口和有效期")
			return
		}
		if command.ExpectedRevision != nil {
			mutation.CheckRevision = true
			mutation.ExpectedRevision = *command.ExpectedRevision
		}
	}
	result := s.writeVariable(r.Context(), store, mutation)
	if r.Context().Err() != nil {
		return
	}
	if result.Err != nil {
		variableError(w, result.Err)
		return
	}
	if account != nil && !slices.Contains(account.Read, namespace+":"+command.Key) {
		respond(w, http.StatusOK, map[string]bool{"accepted": true})
		return
	}
	if operation.IsCollection() {
		response := map[string]any{"applied": result.Applied, "overlay": result.overlay}
		if result.Value.Revision != 0 {
			response["variable"] = variableViewOf(result.Value)
		}
		if result.Popped != nil {
			response["popped"], response["popped_json"] = result.Popped, string(result.Popped)
		}
		respond(w, http.StatusOK, response)
		return
	}
	switch mutation.Operation {
	case automation.VariableChangeDelete:
		respond(w, http.StatusOK, map[string]any{"deleted": result.Applied, "overlay": result.overlay})
	case automation.VariableChangeCAS:
		if !result.Applied {
			respond(w, http.StatusConflict, map[string]bool{"swapped": false})
			return
		}
		respond(w, http.StatusOK, map[string]any{"swapped": true, "variable": variableViewOf(result.Value), "overlay": result.overlay})
	default:
		respond(w, http.StatusOK, map[string]any{"variable": variableViewOf(result.Value), "overlay": result.overlay})
	}
}

func collectionLimits(m *automation.VariableMutation, capacity, seconds *int) bool {
	appendItem := m.Operation != automation.VariableQueuePop && m.Operation != automation.VariableSetRemove
	if appendItem != (capacity != nil) || (m.Operation == automation.VariableWindowAdd) != (seconds != nil) {
		return false
	}
	if capacity != nil {
		m.Capacity = *capacity
	}
	if seconds != nil {
		m.WindowSeconds = *seconds
	}
	return true
}

type variableOverlayDeadline struct {
	at       time.Time
	attempts int
}

// Caller serializes overlay updates with variableMutationMu. Retain a deadline
// instead of a second copy of the JSON for every bound variable.
func (s *Server) updateVariableOverlay(namespace, key string, value *automation.Variable) map[string]any {
	if s.gateway == nil {
		return map[string]any{"files_updated": 0}
	}
	payload := json.RawMessage("null")
	var appearance app.AppearanceValue
	if value != nil {
		payload = value.JSON
		appearance = app.AppearanceValue{JSON: payload, ExpiresAt: value.ExpiresAt}
	}
	s.gateway.UpdateAppearanceVariable(namespace+":"+key, appearance)
	updated, err := s.gateway.UpdateVariableOverlay(namespace, key, payload)
	result := map[string]any{"files_updated": updated}
	if err != nil {
		result["error"] = "部分动态叠加素材未更新，请检查素材目录和运行状态"
	}
	if updated > 0 || err != nil {
		s.trackVariableOverlay(namespace+":"+key, value, err, 0)
	}
	return result
}

func (s *Server) trackVariableOverlay(binding string, value *automation.Variable, writeErr error, attempts int) {
	s.variableMu.Lock()
	defer s.variableMu.Unlock()
	if s.variableRoot == nil || s.variableStore == nil || s.gateway == nil {
		return
	}
	var next variableOverlayDeadline
	if value != nil {
		next.at = value.ExpiresAt
	}
	if writeErr != nil {
		if attempts < 6 {
			retry := time.Now().Add(time.Second << attempts)
			if next.at.IsZero() || retry.Before(next.at) {
				next.at = retry
				next.attempts = attempts + 1
			}
		} else {
			slog.Warn("variable overlay retry limit reached")
		}
	}
	if next.at.IsZero() {
		delete(s.variableWatch, binding)
	} else {
		if s.variableWatch == nil {
			s.variableWatch = make(map[string]variableOverlayDeadline)
		}
		s.variableWatch[binding] = next
	}
	if s.variableStop != nil {
		s.wakeVariableWatcherLocked()
		return
	}
	if len(s.variableWatch) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(s.variableRoot)
	done, wake := make(chan struct{}), make(chan struct{}, 1)
	s.variableStop, s.variableDone, s.variableWake = cancel, done, wake
	go s.watchVariableOverlays(ctx, s.variableStore, s.gateway, done, wake)
}

func (s *Server) wakeVariableWatcherLocked() {
	select {
	case s.variableWake <- struct{}{}:
	default:
	}
}

// A single on-demand timer tracks the next expiry or retry. A change may
// shorten the deadline, retire the last binding or supersede a pending write.
func (s *Server) watchVariableOverlays(ctx context.Context, store *automation.Variables, gateway *app.Gateway, done, wake chan struct{}) {
	defer close(done)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		s.variableMu.Lock()
		if s.variableDone != done {
			s.variableMu.Unlock()
			return
		}
		if len(s.variableWatch) == 0 {
			s.variableStop()
			s.variableStop, s.variableDone, s.variableWake, s.variableWatch = nil, nil, nil, nil
			s.variableMu.Unlock()
			return
		}
		var binding string
		var due variableOverlayDeadline
		for name, candidate := range s.variableWatch {
			if binding == "" || candidate.at.Before(due.at) {
				binding, due = name, candidate
			}
		}
		s.variableMu.Unlock()
		timer.Reset(time.Until(due.at))
		select {
		case <-ctx.Done():
			return
		case <-wake:
			continue
		case <-timer.C:
		}
		s.variableMutationMu.Lock()
		s.variableMu.Lock()
		valid := s.variableDone == done && s.variableWatch[binding] == due
		s.variableMu.Unlock()
		if valid && ctx.Err() == nil {
			namespace, key, _ := strings.Cut(binding, ":")
			value, found, err := store.Get(variablePrincipal, namespace, key)
			var live *automation.Variable
			payload := json.RawMessage("null")
			if found {
				live, payload = &value, value.JSON
			}
			if err == nil {
				var updated int
				updated, err = gateway.UpdateVariableOverlay(namespace, key, payload)
				if updated == 0 && err == nil {
					live = nil
				}
			}
			s.trackVariableOverlay(binding, live, err, due.attempts)
		}
		s.variableMutationMu.Unlock()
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
	case errors.Is(err, errVariableWriteQueueFull):
		fail(w, http.StatusTooManyRequests, "变量写入排队已满，请稍后重试")
	case errors.Is(err, errVariablePersistence):
		fail(w, http.StatusServiceUnavailable, "无法保存变量快照，请检查配置目录权限")
	case errors.Is(err, automation.ErrHistoryUnavailable):
		fail(w, http.StatusConflict, "请先在持久化设置中开启「重启后保留变量」，保存并重启网关")
	case errors.Is(err, automation.ErrVariablePermission):
		fail(w, http.StatusForbidden, "命名空间权限不足")
	case errors.Is(err, automation.ErrInvalidKey):
		fail(w, http.StatusBadRequest, "变量名无效")
	case errors.Is(err, automation.ErrVariableFull):
		fail(w, http.StatusConflict, "集合或队列已满，请释放条目或提高容量")
	case errors.Is(err, automation.ErrVariableConflict):
		fail(w, http.StatusConflict, "修订号已变化，请重新读取变量后重试")
	case errors.Is(err, automation.ErrVariableClock):
		fail(w, http.StatusConflict, "时间窗口含未来采样，请核对网关时钟")
	case errors.Is(err, automation.ErrVariableCollection):
		fail(w, http.StatusUnprocessableEntity, "请检查单项类型、容量（1–300）、窗口秒数（1–86400）与已有内容。窗口参数须与创建时一致")
	case errors.Is(err, automation.ErrVariableTTL), errors.Is(err, automation.ErrVariableJSON), errors.Is(err, automation.ErrVariableType), errors.Is(err, automation.ErrVariableInteger), errors.Is(err, automation.ErrVariableOverflow), errors.Is(err, automation.ErrVariableRevision):
		fail(w, http.StatusUnprocessableEntity, "变量类型、JSON 值、整数范围或有效期无效")
	case errors.Is(err, automation.ErrEntryTooLarge):
		fail(w, http.StatusRequestEntityTooLarge, "变量超过单值字节限制（4 KiB，含命名空间、变量名和修订号）")
	case errors.Is(err, automation.ErrEntryLimit), errors.Is(err, automation.ErrByteLimit):
		fail(w, http.StatusTooManyRequests, "变量存储已达到容量限制")
	default:
		fail(w, http.StatusConflict, "变量操作未能应用")
	}
}
