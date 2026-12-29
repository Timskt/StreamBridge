package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/webhook"
)

const (
	workflowGraphLimit        = config.WorkflowGraphLimit
	workflowGraphVersionLimit = 8
	workflowGraphRequestLimit = 128 << 10
	workflowGraphDiskLimit    = 1 << 20
	workflowGraphSuffix       = ".streambridge-workflows.json"
)

var errWorkflowGraphPaused = errors.New("workflow graph is paused")
var errWorkflowRevision = errors.New("workflow graph revision changed")

// External inputs use graph.<id> as the node ID. Runtime definitions are
// immutable snapshots, so in-flight actions may finish during a save or pause.
type workflowGraphDefinition struct {
	ID               string                          `json:"id"`
	Name             string                          `json:"name,omitempty"`
	Paused           bool                            `json:"paused"`
	Entry            string                          `json:"entry"`
	CooldownSeconds  int                             `json:"cooldown_seconds,omitempty"`
	DebounceMS       int                             `json:"debounce_ms,omitempty"`
	IntervalSeconds  int                             `json:"interval_seconds,omitempty"`
	Schedule         *config.Schedule                `json:"schedule,omitempty"`
	Alert            *workflowAlert                  `json:"alert,omitempty"`
	ReplayTTLSeconds int                             `json:"replay_ttl_seconds,omitempty"`
	Nodes            []automation.GraphNode          `json:"nodes"`
	Positions        map[string]workflowNodePosition `json:"positions,omitempty"`
}

// Positions are canvas coordinates used by the editor and exported with the graph.
// Execution and integration grants depend only on the graph steps.
type workflowNodePosition struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type workflowGraphRevision struct {
	Revision uint64                    `json:"revision"`
	Saved    time.Time                 `json:"saved,omitempty,omitzero"`
	Graphs   []workflowGraphDefinition `json:"graphs"`
}

type workflowGraphState struct {
	Current  workflowGraphRevision   `json:"current"`
	History  []workflowGraphRevision `json:"history"`
	programs map[string]*workflowGraphProgram
}

type workflowGraphCommand struct {
	YAML            string                   `json:"yaml,omitempty"`
	Operation       string                   `json:"operation"`
	Revision        *uint64                  `json:"revision,omitempty"`
	RestoreRevision uint64                   `json:"restore_revision,omitempty"`
	Graph           *workflowGraphDefinition `json:"graph,omitempty"`
	Step            *automation.GraphNode    `json:"step,omitempty"`
	ID              string                   `json:"id,omitempty"`
	EventID         string                   `json:"event_id,omitempty"`
	Payload         json.RawMessage          `json:"payload,omitempty"`
	InitialHot      map[string]bool          `json:"initial_hot,omitempty"`
}

type workflowGraphProgram struct {
	*automation.WorkflowGraph
	calendar       *config.ScheduleMatcher
	location       *time.Location
	integration    workflowPermissions
	hysteresisBits map[string]uint32
}

func compileEditorGraphs(graphs []workflowGraphDefinition) (map[string]*workflowGraphProgram, error) {
	if len(graphs) > workflowGraphLimit {
		return nil, errors.New("工作流数量超过上限")
	}
	result := make(map[string]*workflowGraphProgram, len(graphs))
	for _, graph := range graphs {
		if graph.ReplayTTLSeconds < 0 || graph.ReplayTTLSeconds > workflowReplayMaxTTL {
			return nil, errors.New("回放保留时间须为 0 至 600 秒")
		}
		if !config.ValidWorkflowID(graph.ID) || len(graph.Name) > 120 || graph.CooldownSeconds < 0 || graph.CooldownSeconds > 3600 {
			return nil, errors.New("请检查工作流标识、名称或冷却时间")
		}
		if _, exists := result[graph.ID]; exists {
			return nil, errors.New("工作流标识重复")
		}
		program, err := automation.CompileWorkflowGraph(graph.Entry, graph.Nodes)
		if err != nil {
			return nil, fmt.Errorf("工作流 %s 的步骤或连线无效 (%w)", graph.ID, err)
		}
		if err := validateWorkflowPositions(graph); err != nil {
			return nil, err
		}
		for _, node := range graph.Nodes {
			if err := validateWorkflowDeclaration(node); err != nil {
				return nil, fmt.Errorf("工作流 %s 步骤 %s %w", graph.ID, node.ID, err)
			}
		}
		compiled := &workflowGraphProgram{WorkflowGraph: program, integration: compileWorkflowPermissions(graph.Nodes)}
		for i, node := range graph.Nodes {
			if node.Hysteresis != nil {
				if compiled.hysteresisBits == nil {
					compiled.hysteresisBits = make(map[string]uint32)
				}
				compiled.hysteresisBits[node.ID] = 1 << i
			}
		}
		if err := compiled.compileTrigger(graph); err != nil {
			return nil, fmt.Errorf("工作流 %s %w", graph.ID, err)
		}
		result[graph.ID] = compiled
	}
	return result, nil
}

func validateWorkflowPositions(graph workflowGraphDefinition) error {
	const extent = 4096
	if len(graph.Positions) > len(graph.Nodes) {
		return errors.New("画布位置数量超出工作流节点数")
	}
	count := 0
	for _, node := range graph.Nodes {
		position, exists := graph.Positions[node.ID]
		if !exists {
			continue
		}
		count++
		if position.X < 0 || position.X > extent || position.Y < 0 || position.Y > extent {
			return errors.New("画布位置超出范围")
		}
	}
	if count != len(graph.Positions) {
		return errors.New("画布位置引用了未知节点")
	}
	return nil
}

// Require unique canonical fields for statically authorized destinations.
func uniqueWorkflowFields(data []byte, fields map[string]bool) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || !fields[key] {
			return false
		}
		delete(fields, key)
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
	}
	end, err := decoder.Token()
	return err == nil && end == json.Delim('}') && decoder.Decode(new(any)) == io.EOF
}

func validateWorkflowDeclaration(node automation.GraphNode) error {
	if node.Hysteresis != nil {
		key := node.Hysteresis.Namespace + ":" + node.Hysteresis.Key
		if app.Lite || strings.Contains(node.Hysteresis.Namespace, ":") || !validVariableGrant(key) {
			return errors.New("滞回状态需要固定命名空间和布尔变量名")
		}
		return nil
	}
	if node.When != nil || node.Script != "" {
		return nil
	}
	// For dynamic values, check only static fields with a representative
	// value of the declared type. Real events use the same action validator.
	payload := node.Payload
	switch node.Action {
	case "set_variable", "recording_trigger", "director_scene", "appearance", "webhook":
	default:
		return errors.New("包含未知动作")
	}
	if node.ValuePath != "" {
		if node.Action != "set_variable" {
			return errors.New("事件字段映射仅用于变量值")
		}
		var command workflowVariableCommand
		fields := map[string]bool{"namespace": true, "key": true, "type": true, "ttl_seconds": true}
		if !uniqueWorkflowFields(payload, fields) || decodeWorkflowPayload(payload, &command) != nil || command.Value != nil {
			return errors.New("变量字段映射需要固定变量参数并留空 value")
		}
		examples := map[automation.VariableType]string{"string": `""`, "number": "0", "bool": "false", "null": "null", "array": "[]", "object": "{}"}
		command.Value = json.RawMessage(examples[command.Type])
		payload, _ = json.Marshal(command)
	}
	if (len(payload) != 0 || node.Action == "appearance" || node.Action == "webhook") && validateWorkflowAction(node.Action, payload) != nil {
		return errors.New("包含无效动作参数")
	}
	return nil
}

func (s *Server) graphStateLocked() (*workflowGraphState, error) {
	if s.workflowGraphs != nil {
		return s.workflowGraphs, nil
	}
	path := s.path + workflowGraphSuffix
	info, err := os.Lstat(path)
	state := &workflowGraphState{}
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil || !info.Mode().IsRegular() || info.Size() > workflowGraphDiskLimit || checkPrivateFile(info) != nil {
			return nil, errors.New("工作流定义文件不可用")
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		opened, err := file.Stat()
		if err != nil || !os.SameFile(info, opened) {
			return nil, errors.New("工作流定义文件已变更")
		}
		data, err := io.ReadAll(io.LimitReader(file, workflowGraphDiskLimit+1))
		if err != nil || len(data) > workflowGraphDiskLimit || decodeWorkflowPayload(data, state) != nil || len(state.History) > workflowGraphVersionLimit || state.Current.Revision == 0 {
			return nil, errors.New("工作流定义文件格式无效")
		}
		prior := state.Current.Revision
		for _, archived := range state.History {
			if archived.Revision == 0 || archived.Revision >= prior || len(archived.Graphs) > workflowGraphLimit || archived.Saved.IsZero() {
				return nil, errors.New("工作流历史版本无效")
			}
			prior = archived.Revision
		}
	}
	state.programs, err = compileEditorGraphs(state.Current.Graphs)
	if err != nil {
		return nil, err
	}
	s.workflowGraphs = state
	return state, nil
}

func (s *Server) workflowGraphsAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && !workflowReadOriginAllowed(r) {
		fail(w, http.StatusForbidden, "仅允许工作台同源访问")
		return
	}
	if app.Lite {
		fail(w, http.StatusNotImplemented, "工作流编排需要标准版")
		return
	}
	if mode := r.URL.Query().Get("set"); mode != "" {
		switch {
		case r.Method == http.MethodGet && mode == "export":
			s.exportWorkflowSet(w)
		case r.Method == http.MethodPost:
			s.importWorkflowSet(w, r)
		default:
			fail(w, http.StatusBadRequest, "不支持此工作流集合操作")
		}
		return
	}
	if r.Method == http.MethodGet {
		s.workflowMu.Lock()
		state, err := s.graphStateLocked()
		s.workflowMu.Unlock()
		if err != nil {
			fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
			return
		}
		versions := make([]workflowGraphRevision, 0, len(state.History))
		for _, version := range state.History {
			versions = append(versions, workflowGraphRevision{Revision: version.Revision, Saved: version.Saved})
		}
		respond(w, http.StatusOK, map[string]any{"current": state.Current, "versions": versions, "automatic": s.gateway != nil})
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许工作台同源 JSON 提交")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, workflowGraphRequestLimit))
	decoder.DisallowUnknownFields()
	var command workflowGraphCommand
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查工作流命令和请求大小")
		return
	}
	if command.Operation != "debug" && command.Step != nil {
		fail(w, http.StatusBadRequest, "仅单步调试允许 step 字段")
		return
	}
	if command.InitialHot != nil && command.Operation != "debug" && command.Operation != "simulate" {
		fail(w, http.StatusBadRequest, "滞回初始状态仅用于单步调试和模拟")
		return
	}
	if command.YAML != "" && command.Operation != "import_yaml" {
		fail(w, http.StatusBadRequest, "仅导入时允许 yaml 字段")
		return
	}
	switch command.Operation {
	case "import_yaml", "export_yaml":
		workflowYAMLPreview(w, command)
	case "simulate", "debug", "replay":
		if len(command.Payload) > workflowRequestLimit {
			fail(w, http.StatusRequestEntityTooLarge, "工作流载荷超过 16 KiB 限制")
			return
		}
		if !s.workflowSimulateMu.TryLock() {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusTooManyRequests, "已有工作流在模拟")
			return
		}
		defer s.workflowSimulateMu.Unlock()
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if command.Operation == "debug" {
			s.debugWorkflowStep(w, ctx, command)
			return
		}
		if command.Operation == "replay" {
			s.replayWorkflow(w, ctx, command)
			return
		}
		if command.Graph == nil || command.ID != "" || command.EventID != "" || command.RestoreRevision != 0 || command.Revision != nil {
			fail(w, http.StatusBadRequest, "模拟需要一个完整的工作流定义")
			return
		}
		s.simulateWorkflowGraph(w, ctx, command)
	case "trigger":
		if command.Graph != nil || command.RestoreRevision != 0 || command.EventID == "" || !config.ValidWorkflowID(command.ID) {
			fail(w, http.StatusBadRequest, "执行需要工作流标识和 event_id")
			return
		}
		event := automation.WorkflowEvent{ID: command.EventID, NodeID: "graph." + command.ID, Payload: workflowEventPayload(command.Payload), Origin: "manual"}
		reply, err := s.triggerWorkflowGraph(r.Context(), event, command.ID, command.Revision)
		if err != nil {
			s.workflowError(w, err)
			return
		}
		status := http.StatusOK
		if reply.Pending {
			status = http.StatusAccepted
		} else if !reply.Success {
			status = http.StatusUnprocessableEntity
		}
		respond(w, status, map[string]any{"execution": reply})
	case "save", "delete", "restore", "pause", "resume":
		s.updateWorkflowGraphs(w, command)
	default:
		fail(w, http.StatusBadRequest, "不支持此工作流命令")
	}
}

func (s *Server) simulateWorkflowGraph(w http.ResponseWriter, ctx context.Context, command workflowGraphCommand) {
	programs, err := compileEditorGraphs([]workflowGraphDefinition{*command.Graph})
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	payload := workflowEventPayload(command.Payload)
	program := programs[command.Graph.ID]
	for id := range command.InitialHot {
		if program.hysteresisBits[id] == 0 {
			fail(w, http.StatusBadRequest, "初始状态只能指定当前图中的滞回步骤")
			return
		}
	}
	trace, err := program.WalkWithHysteresis(ctx, payload, time.Now(), validateWorkflowStep, func(id string, _ automation.WorkflowHysteresis, _ automation.WorkflowHysteresisZone) (bool, error) {
		return command.InitialHot[id], nil
	})
	respond(w, http.StatusOK, map[string]any{"trace": trace, "valid": err == nil, "side_effects": false})
}

func (s *Server) updateWorkflowGraphs(w http.ResponseWriter, command workflowGraphCommand) {
	if command.Revision == nil || command.Payload != nil || command.EventID != "" ||
		(command.Operation == "save" || command.Operation == "restore") && command.ID != "" ||
		(command.Operation == "save") != (command.Graph != nil) ||
		(command.Operation == "restore") != (command.RestoreRevision != 0) ||
		(command.Operation == "delete" || command.Operation == "pause" || command.Operation == "resume") != config.ValidWorkflowID(command.ID) {
		fail(w, http.StatusBadRequest, "请检查命令参数和当前版本")
		return
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	state, ok := s.workflowRevisionLocked(w, *command.Revision)
	if !ok {
		return
	}
	graphs := append([]workflowGraphDefinition(nil), state.Current.Graphs...)
	id := command.ID
	if command.Graph != nil {
		id = command.Graph.ID
	}
	index := -1
	for i, graph := range graphs {
		if graph.ID == id {
			index = i
			break
		}
	}
	switch command.Operation {
	case "save":
		if index < 0 {
			graphs = append(graphs, *command.Graph)
		} else {
			graphs[index] = *command.Graph
		}
	case "restore":
		restored := false
		for _, archived := range state.History {
			if archived.Revision == command.RestoreRevision {
				graphs = archived.Graphs
				restored = true
				break
			}
		}
		if !restored {
			fail(w, http.StatusNotFound, "工作流历史版本不存在")
			return
		}
	default:
		if index < 0 {
			fail(w, http.StatusNotFound, "工作流不存在")
			return
		}
		if command.Operation == "delete" {
			graphs = append(graphs[:index], graphs[index+1:]...)
		} else {
			graphs[index].Paused = command.Operation == "pause"
		}
	}
	programs, err := compileEditorGraphs(graphs)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	next, data, ok := prepareWorkflowRevision(w, state, graphs, programs, false)
	if ok && s.saveWorkflowRevision(w, next, data, command.Operation, id) {
		respond(w, http.StatusOK, map[string]any{"current": next.Current})
	}
}

func (s *Server) workflowRevisionLocked(w http.ResponseWriter, revision uint64) (*workflowGraphState, bool) {
	state, err := s.graphStateLocked()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return nil, false
	}
	if revision != state.Current.Revision || state.Current.Revision >= math.MaxUint64-1 {
		fail(w, http.StatusConflict, "工作流版本已更新，请刷新后重试")
		return nil, false
	}
	return state, true
}

func prepareWorkflowRevision(w http.ResponseWriter, state *workflowGraphState,
	graphs []workflowGraphDefinition, programs map[string]*workflowGraphProgram, preservePrior bool,
) (*workflowGraphState, []byte, bool) {
	next := &workflowGraphState{Current: workflowGraphRevision{Revision: state.Current.Revision + 1, Saved: time.Now().UTC(), Graphs: graphs}, programs: programs}
	if state.Current.Revision != 0 {
		next.History = append([]workflowGraphRevision{state.Current}, state.History...)
		if len(next.History) > workflowGraphVersionLimit {
			next.History = next.History[:workflowGraphVersionLimit]
		}
	}
	data, err := json.Marshal(next)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "工作流定义无效")
		return nil, nil, false
	}
	minHistory := 0
	if preservePrior && state.Current.Revision != 0 {
		minHistory = 1
	}
	for len(data) > workflowGraphDiskLimit && len(next.History) > minHistory {
		next.History = next.History[:len(next.History)-1]
		data, _ = json.Marshal(next)
	}
	if len(data) > workflowGraphDiskLimit {
		message := "工作流存储达到容量上限"
		if minHistory != 0 {
			message = "工作流集合与回滚版本合计超过存储上限"
		}
		fail(w, http.StatusRequestEntityTooLarge, message)
		return nil, nil, false
	}
	return next, data, true
}

func (s *Server) saveWorkflowRevision(w http.ResponseWriter, next *workflowGraphState, data []byte, operation, id string) bool {
	if err := atomicPrivateWrite(s.path+workflowGraphSuffix, data); err != nil {
		fail(w, http.StatusConflict, "无法保存工作流定义，请检查配置目录权限")
		return false
	}
	s.workflowGraphs = next
	s.syncWorkflowScheduleLocked(operation, id)
	s.workflowInput.replay.restrict(next)
	return true
}

func workflowEventPayload(payload []byte) []byte {
	if len(payload) == 0 {
		return []byte("{}")
	}
	return payload
}

func (s *Server) triggerWorkflowEvent(ctx context.Context, event automation.WorkflowEvent) (automation.WorkflowExecution, error) {
	if id, isGraph := strings.CutPrefix(event.NodeID, "graph."); isGraph {
		return s.triggerWorkflowGraph(ctx, event, id, nil)
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		return automation.WorkflowExecution{}, err
	}
	return workflow.Trigger(ctx, event, s.executeWorkflow)
}

func (s *Server) triggerWorkflowGraph(ctx context.Context, event automation.WorkflowEvent, id string, expected *uint64) (automation.WorkflowExecution, error) {
	if app.Lite {
		return automation.WorkflowExecution{}, automation.ErrWorkflowNode
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		return automation.WorkflowExecution{}, err
	}
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	if err != nil {
		s.workflowMu.Unlock()
		return automation.WorkflowExecution{}, err
	}
	revision := state.Current.Revision
	if expected != nil && *expected != revision {
		s.workflowMu.Unlock()
		return automation.WorkflowExecution{}, errWorkflowRevision
	}
	definition := state.graphAt(id, revision)
	if definition == nil {
		s.workflowMu.Unlock()
		return automation.WorkflowExecution{}, automation.ErrWorkflowNode
	}
	if definition.Paused {
		s.workflowMu.Unlock()
		return automation.WorkflowExecution{}, errWorkflowGraphPaused
	}
	node := automation.WorkflowNode{ID: event.NodeID, Action: "graph", Timeout: 3 * time.Second, Attempts: 1,
		Cooldown: time.Duration(definition.CooldownSeconds) * time.Second}
	if event.Origin == "manual" || event.Origin == "http" || event.Origin == "mqtt" {
		node.Debounce = time.Duration(definition.DebounceMS) * time.Millisecond
	}
	retention := time.Duration(definition.ReplayTTLSeconds) * time.Second
	program := state.programs[id]
	execute := func(ctx context.Context, event automation.WorkflowEvent) ([]automation.WorkflowGraphTrace, error) {
		var receipts map[string]string
		var webhookIssue string
		var previous uint32
		var stopAt string
		var resolve automation.WorkflowHysteresisResolver
		if len(program.hysteresisBits) != 0 {
			resolve = func(step string, spec automation.WorkflowHysteresis, zone automation.WorkflowHysteresisZone) (bool, error) {
				prior, err := s.applyWorkflowHysteresis(ctx, spec, zone)
				if prior {
					previous |= program.hysteresisBits[step]
				}
				if err != nil {
					stopAt = step
				}
				return prior, err
			}
		}
		trace, err := program.WalkWithHysteresis(ctx, event.Payload, event.At, func(step automation.GraphNode, payload []byte) error {
			if step.Action == "webhook" {
				command, valid := decodeWorkflowWebhook(payload)
				if !valid {
					return errWorkflowPayload
				}
				receipt, err := s.gateway.NotifyWorkflow(webhook.WorkflowNotice{
					Receiver: command.Receiver, Level: command.Level, Graph: id, Revision: revision, Node: step.ID, Origin: event.Origin,
				})
				if errors.Is(err, webhook.ErrQueueFull) {
					webhookIssue = "接收方队列已满"
					return automation.ErrWorkflowRetry
				}
				if err != nil {
					webhookIssue = "接收方未启用工作流投递或尚未生效"
					return errWorkflowActionFailed
				}
				if receipts == nil {
					receipts = make(map[string]string)
				}
				receipts[step.ID] = receipt
				return nil
			}
			if err := validateWorkflowAction(step.Action, payload); err != nil {
				return errWorkflowPayload
			}
			command := automation.WorkflowEvent{ID: event.ID, NodeID: step.ID, Payload: payload, At: event.At}
			err := s.executeWorkflow(ctx, automation.WorkflowNode{ID: step.ID, Action: step.Action}, command)
			if err != nil && !errors.Is(err, automation.ErrWorkflowRetry) {
				return errWorkflowActionFailed
			}
			return err
		}, resolve)
		for i := range trace {
			step := &trace[i]
			if receipt := receipts[step.ID]; receipt != "" {
				step.Outcome, step.Receipt = "queued", receipt
			} else if step.Action == "webhook" && step.Outcome == "failed" {
				step.Issue = webhookIssue
			}
		}
		if retention > 0 {
			s.workflowMu.Lock()
			if s.workflowGraphs.graphAt(id, revision) != nil {
				s.workflowInput.replay.add(s.workflowSchedule.ctx, workflowReplaySample{workflowReplayRef: workflowReplayRef{
					ID: id, EventID: event.ID, Revision: revision, At: event.At, ExpiresAt: event.At.Add(retention),
				}, payload: event.Payload, previous: previous, hysteresisFailedAt: stopAt})
				s.workflowInput.replay.restrict(s.workflowGraphs)
			}
			s.workflowMu.Unlock()
		}
		return trace, err
	}
	if node.Debounce == 0 {
		s.workflowMu.Unlock()
		return workflow.TriggerGraph(ctx, event, node, revision, execute)
	}
	// Queue and wake atomically with respect to pausing or replacing this graph.
	defer s.workflowMu.Unlock()
	if s.workflowSchedule.ctx == nil || s.workflowSchedule.ctx.Err() != nil {
		return automation.WorkflowExecution{}, automation.ErrWorkflowNode
	}
	result, err := workflow.TriggerGraph(ctx, event, node, revision, execute)
	if result.Pending {
		s.wakeWorkflowLocked()
	}
	return result, err
}

var errWorkflowActionFailed = errors.New("workflow action failed")
