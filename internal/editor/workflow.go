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
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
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
	EventID   string          `json:"event_id"`
	NodeID    string          `json:"node_id"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

func (s *Server) workflowForEditor() (*automation.Workflow, error) {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	if s.workflow != nil {
		return s.workflow, nil
	}
	workflow, err := automation.NewWorkflow(automation.WorkflowLimits{
		MaxNodes:        8,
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
	if r.URL.Path != "/api/workflow" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.code)) != 1 {
		fail(w, http.StatusUnauthorized, "编辑码无效")
		return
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
		respond(w, http.StatusOK, map[string]any{
			"nodes":   workflowNodeViews(workflow.Nodes()),
			"pending": workflow.PendingCount(),
			"history": workflow.History(),
		})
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
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, workflowRequestLimit))
	decoder.DisallowUnknownFields()
	var command workflowCommand
	if err := decoder.Decode(&command); err != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查工作流命令和请求大小")
		return
	}
	if command.Operation != "trigger" || command.EventID == "" || command.NodeID == "" {
		fail(w, http.StatusBadRequest, "工作流命令需要 operation=trigger、event_id 和 node_id")
		return
	}
	if len(command.Payload) == 0 {
		command.Payload = json.RawMessage("{}")
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流服务暂不可用")
		return
	}
	result, err := workflow.Trigger(r.Context(), automation.WorkflowEvent{ID: command.EventID, NodeID: command.NodeID, Payload: command.Payload}, s.executeWorkflow)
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
		enabled := true
		if node.Action == "set_variable" || node.Action == "director_scene" {
			enabled = !app.Lite
		}
		result = append(result, workflowNodeView{
			ID: node.ID, Action: node.Action, Timeout: node.Timeout.String(),
			Cooldown: durationString(node.Cooldown), Debounce: durationString(node.Debounce),
			Attempts: node.Attempts, Enabled: enabled,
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
	case errors.Is(err, automation.ErrWorkflowDuplicate), errors.Is(err, automation.ErrWorkflowCooldown):
		fail(w, http.StatusConflict, "工作流事件已重复或仍在冷却期")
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

func (s *Server) executeWorkflow(ctx context.Context, node automation.WorkflowNode, event automation.WorkflowEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch node.Action {
	case "set_variable":
		if app.Lite {
			return errors.New("variable workflow requires standard edition")
		}
		var command workflowVariableCommand
		if err := decodeWorkflowPayload(event.Payload, &command); err != nil || (command.Namespace != "" && command.Namespace != variableNamespace) || command.Key == "" || command.Type == "" || command.Value == nil {
			return errWorkflowPayload
		}
		if command.Namespace == "" {
			command.Namespace = variableNamespace
		}
		ttl, err := variableTTL(command.TTLSeconds)
		if err != nil {
			return err
		}
		store, err := s.variableStoreForEditor()
		if err != nil {
			return err
		}
		s.variableMutationMu.Lock()
		value, err := store.Set(variablePrincipal, command.Namespace, command.Key, automation.VariableValue{Type: command.Type, JSON: command.Value}, ttl)
		s.variableMutationMu.Unlock()
		if err != nil {
			return err
		}
		s.updateVariableOverlay(command.Namespace, command.Key, value.JSON, false)
		return nil
	case "recording_trigger":
		var command workflowRecordingCommand
		if err := decodeWorkflowPayload(event.Payload, &command); err != nil || command.Source == "" || s.gateway == nil {
			return errWorkflowPayload
		}
		return s.gateway.TriggerRecording(command.Source)
	case "director_scene":
		if app.Lite || s.gateway == nil {
			return errors.New("director workflow requires standard edition")
		}
		var command app.DirectorCommand
		if err := decodeWorkflowPayload(event.Payload, &command); err != nil {
			return errWorkflowPayload
		}
		_, err := s.gateway.DirectScene(command)
		return err
	default:
		return errors.New("workflow action unavailable")
	}
}
