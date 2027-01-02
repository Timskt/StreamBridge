package editor

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
	"streambridge/internal/recording"
)

const workflowRequestLimit = 16 << 10

var errWorkflowPayload = errors.New("workflow action payload is invalid")

type workflowNodeView struct {
	ID       string `json:"id"`
	Action   string `json:"action"`
	Timeout  string `json:"timeout"`
	Cooldown string `json:"cooldown,omitempty"`
	Debounce string `json:"debounce,omitempty"`
	Attempts int    `json:"attempts"`
	Enabled  bool   `json:"enabled"`
}

type workflowVariableCommand struct {
	Namespace  string                  `json:"namespace"`
	Key        string                  `json:"key"`
	Type       automation.VariableType `json:"type"`
	Value      json.RawMessage         `json:"value"`
	TTLSeconds *int64                  `json:"ttl_seconds"`
}

type workflowRecordingCommand struct {
	Source string `json:"source"`
}

type workflowCommand struct {
	Operation string          `json:"operation"`
	EventID   string          `json:"event_id,omitempty"`
	NodeID    string          `json:"node_id"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

type workflowDebugView struct {
	NodeID      string `json:"node_id"`
	Action      string `json:"action"`
	Valid       bool   `json:"valid"`
	SideEffects bool   `json:"side_effects"`
}

type workflowMetricsView struct {
	automation.WorkflowMetrics
	MQTTDrops   mqttclient.InputDrops `json:"mqtt_drops,omitzero"`
	MQTTClients []app.MQTTConnection  `json:"mqtt_clients,omitempty"`
}

func (s *Server) workflowForEditor() (*automation.Workflow, error) {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	return s.workflowForEditorLocked()
}

func (s *Server) workflowForEditorLocked() (*automation.Workflow, error) {
	if s.workflow != nil {
		return s.workflow, nil
	}
	workflow, err := automation.NewWorkflow(automation.WorkflowLimits{
		MaxNodes:        3 + workflowGraphLimit,
		MaxHistory:      128,
		MaxConcurrency:  1,
		MaxAttempts:     1,
		MaxPayloadBytes: workflowRequestLimit,
		DedupWindow:     10 * time.Minute,
	}, nil)
	if err != nil {
		return nil, err
	}
	for _, node := range []automation.WorkflowNode{
		{ID: "set_variable", Action: "set_variable", Timeout: 2 * time.Second, Attempts: 1},
		{ID: "recording_trigger", Action: "recording_trigger", Timeout: 2 * time.Second, Attempts: 1},
		{ID: "director_scene", Action: "director_scene", Timeout: 2 * time.Second, Attempts: 1},
	} {
		if err := workflow.AddNode(node); err != nil {
			return nil, err
		}
	}
	s.workflow = workflow
	return workflow, nil
}

func (s *Server) workflowAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != "/api/workflow" && r.URL.Path != "/api/workflow/adapters" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.code)) != 1 {
		fail(w, http.StatusUnauthorized, "编辑码无效")
		return
	}
	if r.URL.Path == "/api/workflow/adapters" {
		if s.adapterMonitor == nil {
			http.NotFound(w, r)
			return
		}
		s.adapterMonitor.serve(w, r)
		return
	}
	var query url.Values
	if r.URL.RawQuery != "" {
		var err error
		query, err = url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			fail(w, http.StatusBadRequest, "请检查工作流查询参数")
			return
		}
	}
	if query.Get("view") == "audit" {
		s.serveWorkflowAudit(w, r, query)
		return
	}
	if query.Get("view") == "connections" {
		s.serveWorkflowConnections(w, r)
		return
	}
	if query.Has("view") {
		if r.URL.RawQuery != "view=metrics" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			fail(w, http.StatusBadRequest, "运行统计只接受无请求体的 view=metrics 查询")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			fail(w, http.StatusMethodNotAllowed, "运行统计只接受 GET 请求")
			return
		}
	}
	if r.Method == http.MethodGet {
		if !workflowReadOriginAllowed(r) {
			fail(w, http.StatusForbidden, "仅允许工作台同源访问")
			return
		}
		workflow, err := s.workflowForEditor()
		if err != nil {
			fail(w, http.StatusServiceUnavailable, "工作流服务暂不可用")
			return
		}
		if r.URL.RawQuery == "view=metrics" {
			if app.Lite {
				http.NotFound(w, r)
				return
			}
			respond(w, http.StatusOK, workflowMetricsView{
				WorkflowMetrics: workflow.Metrics(),
				MQTTDrops:       s.gateway.MQTTInputDrops(),
				MQTTClients:     s.gateway.MQTTConnections(),
			})
			return
		}
		result := map[string]any{
			"metrics_enabled": !app.Lite,
			"audit_enabled":   !app.Lite,
			"nodes":           workflowNodeViews(workflow.Nodes()),
			"pending":         workflow.PendingCount(),
			"history":         workflow.History(),
			"replays":         s.workflowInput.replay.refs(),
			"schedules":       s.workflowScheduleStatus(),
			"mqtt_deliveries": s.gateway.MQTTWorkflowDeliveries(),
		}
		if state, retained := s.workflowHistoryView(); state != "" {
			result["history_persistence"] = state
			result["retained_history"] = retained
		}
		if receipts := s.workflowDeliveryView(); receipts != nil {
			result["delivery_receipts"] = receipts
		}
		if s.adapterMonitor != nil {
			result["adapter_monitor"] = true
		}
		if !app.Lite && s.gateway != nil {
			result["connections_enabled"] = true
		}
		respond(w, http.StatusOK, result)
		return
	}
	if r.Method != http.MethodPost || !sameOrigin(r) {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 工作流命令")
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 工作流命令")
		return
	}
	decoder := json.NewDecoder(commandBody(w, r, workflowRequestLimit))
	decoder.DisallowUnknownFields()
	var command workflowCommand
	if err := decoder.Decode(&command); err != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查工作流命令和请求大小")
		return
	}
	if (command.Operation != "trigger" && command.Operation != "debug") || command.NodeID == "" || command.Operation == "trigger" && command.EventID == "" {
		fail(w, http.StatusBadRequest, "工作流命令需要 operation、node_id；执行时还需要 event_id")
		return
	}
	auditWorkflowOperation(w, command.Operation)
	if len(command.Payload) == 0 {
		command.Payload = json.RawMessage("{}")
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流服务暂不可用")
		return
	}
	if command.Operation == "debug" {
		if err := s.validateWorkflowPayload(command.NodeID, workflow.Nodes(), command.Payload); err != nil {
			fail(w, http.StatusUnprocessableEntity, "工作流载荷校验失败")
			return
		}
		for _, node := range workflow.Nodes() {
			if node.ID == command.NodeID {
				auditWorkflowCheck(w, nil)
				respond(w, http.StatusOK, map[string]any{"debug": workflowDebugView{NodeID: node.ID, Action: node.Action, Valid: true, SideEffects: false}})
				return
			}
		}
		fail(w, http.StatusUnprocessableEntity, "工作流节点不存在或参数无效")
		return
	}
	result, err := s.triggerWorkflowEvent(r.Context(), automation.WorkflowEvent{ID: command.EventID, NodeID: command.NodeID, Payload: command.Payload, Origin: "manual", AuditID: workflowAuditID(w)})
	if err != nil {
		s.workflowError(w, err)
		return
	}
	if !result.Pending && !result.Success {
		fail(w, http.StatusUnprocessableEntity, "工作流动作未能应用")
		return
	}
	status := http.StatusOK
	if result.Pending {
		status = http.StatusAccepted
	}
	respond(w, status, map[string]any{"execution": result})
}

func workflowReadOriginAllowed(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if r.Header.Get("Origin") == "" {
		return site == "" || site == "same-origin" || site == "none"
	}
	return sameOrigin(r)
}

func workflowNodeViews(nodes []automation.WorkflowNode) []workflowNodeView {
	result := make([]workflowNodeView, 0, len(nodes))
	for _, node := range nodes {
		result = append(result, workflowNodeView{
			ID: node.ID, Action: node.Action, Timeout: node.Timeout.String(),
			Cooldown: durationString(node.Cooldown), Debounce: durationString(node.Debounce),
			Attempts: node.Attempts, Enabled: !app.Lite,
		})
	}
	return result
}

func durationString(value time.Duration) string {
	if value == 0 {
		return ""
	}
	return value.String()
}

func (s *Server) workflowError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, automation.ErrWorkflowDuplicate):
		w.Header().Set("X-Workflow-Reason", "duplicate")
		fail(w, http.StatusConflict, "工作流事件已重复")
	case errors.Is(err, automation.ErrWorkflowCooldown):
		w.Header().Set("X-Workflow-Reason", "cooldown")
		fail(w, http.StatusConflict, "工作流仍在冷却期")
	case errors.Is(err, errWorkflowGraphPaused):
		w.Header().Set("X-Workflow-Reason", "paused")
		fail(w, http.StatusConflict, "工作流已暂停")
	case errors.Is(err, errWorkflowRevision):
		w.Header().Set("X-Workflow-Reason", "revision")
		fail(w, http.StatusConflict, "工作流版本已变更，请刷新后再执行")
	case errors.Is(err, automation.ErrWorkflowEventLimit):
		fail(w, http.StatusTooManyRequests, "去重窗口的事件容量已满")
	case errors.Is(err, automation.ErrWorkflowReceipt):
		w.Header().Set("X-Workflow-Reason", "receipt_unavailable")
		fail(w, http.StatusServiceUnavailable, "无法确认工作流入站回执，请核对执行记录和配置目录权限")
	case errors.Is(err, automation.ErrWorkflowConcurrency):
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "工作流并发已达到上限")
	case errors.Is(err, automation.ErrWorkflowPayload):
		fail(w, http.StatusRequestEntityTooLarge, "工作流载荷超过 16 KiB 限制")
	case errors.Is(err, automation.ErrWorkflowNode):
		fail(w, http.StatusUnprocessableEntity, "工作流节点不存在或参数无效")
	default:
		fail(w, http.StatusConflict, "工作流事件未能接受")
	}
}

func decodeWorkflowPayload(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errWorkflowPayload
	}
	return nil
}

func decodeWorkflowAppearance(data []byte) (app.AppearanceCommand, bool) {
	var command app.AppearanceCommand
	if !uniqueWorkflowFields(data, map[string]bool{"source": true, "filter": true, "rule": true, "action": true, "event": true}) {
		return command, false
	}
	valid := decodeWorkflowPayload(data, &command) == nil && command.Valid()
	return command, valid
}

// Graph mappings and direct MQTT inputs commit through the same namespace
// gate, variable transaction, private snapshot and live overlay update.
func (s *Server) setWorkflowVariable(ctx context.Context, command workflowVariableCommand) error {
	ttl, err := variableTTL(command.TTLSeconds)
	if err != nil {
		return err
	}
	return s.writeWorkflowVariable(ctx, automation.VariableMutation{
		Principal: variableWorkflow, Operation: automation.VariableChangeSet, TTL: ttl,
		Namespace: defaultVariableNamespace(command.Namespace), Key: command.Key,
		Value: automation.VariableValue{Type: command.Type, JSON: command.Value},
	})
}

func (s *Server) writeWorkflowVariable(ctx context.Context, mutation automation.VariableMutation) error {
	store, err := s.variableStoreForEditor()
	if err != nil {
		return err
	}
	// Workflows keep their original single-command commit. A canceled HTTP
	// batch waiter can return while the queued command is already committing.
	s.variableMutationMu.Lock()
	defer s.variableMutationMu.Unlock()
	result := s.writeOneVariable(ctx, store, mutation)
	err = result.Err
	if errors.Is(err, errVariablePersistence) || errors.Is(err, automation.ErrEntryLimit) || errors.Is(err, automation.ErrByteLimit) {
		return automation.ErrWorkflowRetry
	}
	if err != nil {
		return err
	}
	// An overlay failure is post-commit. Replaying a push would duplicate it.
	if result.overlay["error"] != nil {
		return errWorkflowActionFailed
	}
	return nil
}

func (s *Server) executeWorkflow(ctx context.Context, node automation.WorkflowNode, event automation.WorkflowEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch node.Action {
	case workflowCollectionAction:
		if app.Lite {
			return errWorkflowPayload
		}
		mutation, err := workflowCollectionMutation(event.Payload)
		if err != nil {
			return err
		}
		return s.writeWorkflowVariable(ctx, mutation)
	case "set_variable":
		if app.Lite {
			return errors.New("variable workflow requires standard edition")
		}
		var command workflowVariableCommand
		if err := decodeWorkflowPayload(event.Payload, &command); err != nil || command.Key == "" || command.Type == "" || command.Value == nil {
			return errWorkflowPayload
		}
		return s.setWorkflowVariable(ctx, command)
	case "recording_trigger":
		var command workflowRecordingCommand
		if err := decodeWorkflowPayload(event.Payload, &command); err != nil || command.Source == "" || s.gateway == nil {
			return errWorkflowPayload
		}
		if err := s.gateway.TriggerRecording(command.Source); err != nil {
			if errors.Is(err, recording.ErrTriggerQueueFull) {
				return automation.ErrWorkflowRetry
			}
			return errWorkflowActionFailed
		}
		return nil
	case "appearance":
		command, valid := decodeWorkflowAppearance(event.Payload)
		if app.Lite || s.gateway == nil || !valid {
			return errWorkflowPayload
		}
		if _, err := s.gateway.Appearance(command); err != nil {
			if errors.Is(err, automation.ErrDirectorCooldown) {
				return automation.ErrWorkflowRetry
			}
			return errWorkflowActionFailed
		}
		return nil
	case "director_scene":
		if app.Lite || s.gateway == nil {
			return errors.New("director workflow requires standard edition")
		}
		var command app.DirectorCommand
		if err := decodeWorkflowPayload(event.Payload, &command); err != nil || !validDirectorWorkflowCommand(command) {
			return errWorkflowPayload
		}
		if _, err := s.gateway.DirectScene(command); err != nil {
			if errors.Is(err, automation.ErrDirectorCooldown) || errors.Is(err, automation.ErrDirectorLimit) || errors.Is(err, automation.ErrDirectorOverlayLimit) {
				return automation.ErrWorkflowRetry
			}
			return errWorkflowActionFailed
		}
		return nil
	default:
		return errors.New("workflow action unavailable")
	}
}

// validateWorkflowPayload performs the side-effect-free part of a workflow
// action. The debug API uses the same checks as execution so operators can
// catch malformed commands before triggering a recording, variable mutation
// or scene change. Runtime availability, such as an offline source, remains
// an execution-time concern.
func (s *Server) validateWorkflowPayload(nodeID string, nodes []automation.WorkflowNode, payload []byte) error {
	var node automation.WorkflowNode
	found := false
	for _, candidate := range nodes {
		if candidate.ID == nodeID {
			node = candidate
			found = true
			break
		}
	}
	if !found {
		return errWorkflowPayload
	}
	return validateWorkflowAction(node.Action, payload, s.availableScopes()...)
}

// Draft validation shares the storage limits but does not start a live store.
func validateWorkflowAction(action string, payload []byte, custom ...string) error {
	switch action {
	case workflowCollectionAction:
		mutation, err := workflowCollectionMutation(payload)
		if err != nil {
			return err
		}
		if app.Lite || !config.VariableScopes(custom).Includes(mutation.Namespace) {
			return automation.ErrVariablePermission
		}
		return variableLimits(len(config.VariableNamespaces()) + len(custom)).ValidateCollection(mutation)
	case "set_variable":
		if app.Lite {
			return errors.New("variable workflow requires standard edition")
		}
		var command workflowVariableCommand
		if err := decodeWorkflowPayload(payload, &command); err != nil || command.Key == "" || command.Type == "" || command.Value == nil {
			return errWorkflowPayload
		}
		command.Namespace = defaultVariableNamespace(command.Namespace)
		ttl, err := variableTTL(command.TTLSeconds)
		if err != nil {
			return err
		}
		if !config.VariableScopes(custom).Includes(command.Namespace) {
			return automation.ErrVariablePermission
		}
		return variableLimits(len(config.VariableNamespaces())+len(custom)).ValidateValue(command.Namespace, command.Key, automation.VariableValue{Type: command.Type, JSON: command.Value}, ttl)
	case "recording_trigger":
		var command workflowRecordingCommand
		if err := decodeWorkflowPayload(payload, &command); err != nil || command.Source == "" {
			return errWorkflowPayload
		}
	case "appearance":
		if _, valid := decodeWorkflowAppearance(payload); app.Lite || !valid {
			return errWorkflowPayload
		}
	case "webhook":
		if _, valid := decodeWorkflowWebhook(payload); app.Lite || !valid {
			return errWorkflowPayload
		}
	case workflowSnapshotAction:
		if _, valid := decodeWorkflowSnapshot(payload); app.Lite || !valid {
			return errWorkflowPayload
		}
	case workflowGBPlaybackAction:
		if _, valid := decodeWorkflowGBPlayback(payload); app.Lite || !valid {
			return errWorkflowPayload
		}
	case workflowMQTTPublishAction:
		if _, valid := decodeWorkflowMQTTPublish(payload); app.Lite || !valid {
			return errWorkflowPayload
		}
	case "director_scene":
		if app.Lite {
			return errors.New("director workflow requires standard edition")
		}
		var command app.DirectorCommand
		if err := decodeWorkflowPayload(payload, &command); err != nil || !validDirectorWorkflowCommand(command) {
			return errWorkflowPayload
		}
	default:
		return errors.New("workflow action unavailable")
	}
	return nil
}

func validDirectorWorkflowCommand(command app.DirectorCommand) bool {
	if command.Source == "" || command.Filter == "" || command.TTLSeconds < 0 || command.TTLSeconds > 3600 {
		return false
	}
	switch command.Action {
	case "status":
		return command.ID == "" && command.Scene == "" && command.Mode == "" && command.TTLSeconds == 0
	case "trigger":
		return automation.ValidateDirectorAction(automation.DirectorAction{
			ID: command.ID, SceneID: command.Scene, Mode: automation.DirectorMode(command.Mode), Duration: time.Duration(command.TTLSeconds) * time.Second,
		}) == nil
	case "cancel":
		return command.ID != "" && command.Scene == "" && command.Mode == "" && command.TTLSeconds == 0
	case "renew":
		return command.ID != "" && command.Scene == "" && command.Mode == "" && command.TTLSeconds != 0
	default:
		return false
	}
}
