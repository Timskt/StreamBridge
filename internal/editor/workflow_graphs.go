package editor

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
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
	ID                      string                          `json:"id"`
	Name                    string                          `json:"name,omitempty"`
	Paused                  bool                            `json:"paused"`
	Entry                   string                          `json:"entry"`
	CooldownSeconds         int                             `json:"cooldown_seconds,omitempty"`
	DebounceMS              int                             `json:"debounce_ms,omitempty"`
	IntervalSeconds         int                             `json:"interval_seconds,omitempty"`
	Schedule                *config.Schedule                `json:"schedule,omitempty"`
	CatchUpSeconds          int                             `json:"catch_up_seconds,omitempty"`
	Alert                   *workflowAlert                  `json:"alert,omitempty"`
	ReplayTTLSeconds        int                             `json:"replay_ttl_seconds,omitempty"`
	HistoryTTLSeconds       int                             `json:"history_ttl_seconds,omitempty"`
	PersistScheduleSamples  bool                            `json:"persist_schedule_samples,omitempty"`
	PersistDeliveryReceipts bool                            `json:"persist_delivery_receipts,omitempty"`
	Nodes                   []automation.GraphNode          `json:"nodes"`
	Positions               map[string]workflowNodePosition `json:"positions,omitempty"`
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
	Imported *workflowFileRevision   `json:"imported,omitempty"`
	programs map[string]*workflowGraphProgram
}

type workflowFileRevision struct {
	File     string `json:"file,omitempty"`
	Inline   bool   `json:"inline,omitempty"`
	Digest   string `json:"digest"`
	Revision uint64 `json:"revision"`
}

type workflowDeploymentStatus struct {
	File             string `json:"file,omitempty"`
	Inline           bool   `json:"inline,omitempty"`
	ImportedRevision uint64 `json:"imported_revision,omitempty"`
	Watch            bool   `json:"watch"`
	Rejected         bool   `json:"rejected,omitempty"`
}

type workflowGraphCommand struct {
	Inspect         bool                     `json:"inspect,omitempty"`
	YAML            string                   `json:"yaml,omitempty"`
	Operation       string                   `json:"operation"`
	Revision        *uint64                  `json:"revision,omitempty"`
	RestoreRevision uint64                   `json:"restore_revision,omitempty"`
	Graph           *workflowGraphDefinition `json:"graph,omitempty"`
	Step            *automation.GraphNode    `json:"step,omitempty"`
	ID              string                   `json:"id,omitempty"`
	EventID         string                   `json:"event_id,omitempty"`
	RecordID        string                   `json:"record_id,omitempty"`
	Payload         json.RawMessage          `json:"payload,omitempty"`
	InitialHot      map[string]bool          `json:"initial_hot,omitempty"`
	SampleAt        *time.Time               `json:"sample_at,omitempty"`
}

type workflowGraphProgram struct {
	*automation.WorkflowGraph
	// Only callers need an alternate view of the declarations for authorization
	// and the variable index. These nodes share the revision's immutable payloads.
	boundNodes     []automation.GraphNode
	calendar       *config.ScheduleMatcher
	location       *time.Location
	integration    workflowPermissions
	hysteresisBits map[string]uint32
}

func compileEditorGraphs(graphs []workflowGraphDefinition, custom ...string) (map[string]*workflowGraphProgram, error) {
	if len(graphs) > workflowGraphLimit {
		return nil, errors.New("工作流数量超过上限")
	}
	result := make(map[string]*workflowGraphProgram, len(graphs))
	compiler := newWorkflowCompiler(graphs)
	for _, graph := range graphs {
		if _, exists := result[graph.ID]; exists {
			return nil, errors.New("工作流标识重复")
		}
		program, err := compileEditorGraph(compiler, graph, custom)
		if err != nil {
			return nil, err
		}
		result[graph.ID] = program
	}
	return result, nil
}

func compileEditorGraph(compiler *workflowCompiler, graph workflowGraphDefinition, scopes config.VariableScopes) (*workflowGraphProgram, error) {
	if graph.ReplayTTLSeconds < 0 || graph.ReplayTTLSeconds > workflowReplayMaxTTL {
		return nil, errors.New("回放保留时间须为 0 至 600 秒")
	}
	if err := validateWorkflowHistoryPolicy(graph); err != nil {
		return nil, err
	}
	if !config.ValidWorkflowID(graph.ID) || len(graph.Name) > 120 || graph.CooldownSeconds < 0 || graph.CooldownSeconds > 3600 {
		return nil, errors.New("请检查工作流标识、名称或冷却时间")
	}
	if err := validateWorkflowPositions(graph); err != nil {
		return nil, err
	}
	if len(graph.Nodes) > automation.WorkflowGraphMaxNodes {
		return nil, automation.ErrWorkflowGraph
	}
	var bound []automation.GraphNode
	for i, node := range graph.Nodes {
		if node.ScriptRef != nil && node.ScriptRef.Workflow == graph.ID {
			return nil, fmt.Errorf("工作流 %s 步骤 %s 的脚本引用必须指向其他工作流", graph.ID, node.ID)
		}
		if node.ActionRef != nil {
			action, err := compiler.bindAction(graph.ID, node)
			if err != nil {
				return nil, fmt.Errorf("工作流 %s 步骤 %s %w", graph.ID, node.ID, err)
			}
			if bound == nil {
				bound = slices.Clone(graph.Nodes)
			}
			bound[i] = action
		}
	}
	if bound != nil {
		graph.Nodes = bound
	}
	program, err := compiler.Compile(graph.Entry, graph.Nodes)
	if err != nil {
		return nil, fmt.Errorf("工作流 %s 的步骤或连线无效 (%w)", graph.ID, err)
	}
	compiled := &workflowGraphProgram{WorkflowGraph: program, boundNodes: bound, integration: compileWorkflowPermissions(graph.Nodes)}
	for i, node := range graph.Nodes {
		if err := validateWorkflowDeclaration(node, scopes...); err != nil {
			return nil, fmt.Errorf("工作流 %s 步骤 %s %w", graph.ID, node.ID, err)
		}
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
	return compiled, nil
}

type workflowCompiler struct {
	automation.WorkflowGraphCompiler
	graphs   []workflowGraphDefinition
	revision uint64
}

func newWorkflowCompiler(graphs []workflowGraphDefinition) *workflowCompiler {
	compiler := &workflowCompiler{graphs: graphs}
	compiler.ResolveScript = func(ref automation.GraphScriptReference) (string, bool) {
		if !config.ValidWorkflowID(ref.Workflow) {
			return "", false
		}
		source := inlineWorkflowScript(findWorkflowGraph(graphs, ref.Workflow), ref.Node)
		return source, source != ""
	}
	return compiler
}

func sharedWorkflowAction(graph *workflowGraphDefinition, id string) automation.GraphNode {
	if graph != nil {
		for _, node := range graph.Nodes {
			if node.ID == id && node.ShareAction {
				return node
			}
		}
	}
	return automation.GraphNode{}
}

func (c *workflowCompiler) bindAction(caller string, node automation.GraphNode) (automation.GraphNode, error) {
	ref := node.ActionRef
	if !config.ValidWorkflowID(ref.Workflow) || ref.Workflow == caller {
		return automation.GraphNode{}, errors.New("复用已共享动作须选择另一个工作流")
	}
	source := sharedWorkflowAction(findWorkflowGraph(c.graphs, ref.Workflow), ref.Node)
	return node.BindAction(source)
}

func inlineWorkflowScript(graph *workflowGraphDefinition, id string) string {
	if graph != nil {
		for _, node := range graph.Nodes {
			if node.ID == id && node.ScriptRef == nil {
				return node.Script
			}
		}
	}
	return ""
}

func (s *Server) workflowDraftCompiler(nodes []automation.GraphNode) (*workflowCompiler, error) {
	for _, node := range nodes {
		if node.ScriptRef != nil || node.ActionRef != nil {
			s.workflowMu.Lock()
			state, err := s.graphStateLocked()
			s.workflowMu.Unlock()
			if err != nil {
				return nil, errors.New("引用所需的工作流定义暂不可用")
			}
			compiler := newWorkflowCompiler(state.Current.Graphs)
			compiler.revision = state.Current.Revision
			return compiler, nil
		}
	}
	return new(workflowCompiler), nil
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

func knownWorkflowAction(action string) bool {
	switch action {
	case "set_variable", workflowCollectionAction, "recording_trigger", "director_scene", "appearance", "webhook", workflowSnapshotAction, workflowMQTTPublishAction, workflowGBPlaybackAction:
		return true
	}
	return false
}

func validateWorkflowDeclaration(node automation.GraphNode, custom ...string) error {
	if node.ShareAction && !shareableWorkflowAction(node) {
		return errors.New("共享动作需要可独立授权的固定参数，场景仅允许触发")
	}
	if node.Hysteresis != nil {
		key := node.Hysteresis.Namespace + ":" + node.Hysteresis.Key
		if app.Lite || !config.VariableScopes(custom).Includes(node.Hysteresis.Namespace) || !validVariableGrant(key) {
			return errors.New("滞回状态需要固定命名空间和布尔变量名")
		}
		return nil
	}
	if node.When != nil || node.IsScript() {
		return nil
	}
	// For dynamic values, check only static fields with a representative
	// value of the declared type. Real events use the same action validator.
	payload := node.Payload
	if !knownWorkflowAction(node.Action) {
		return errors.New("包含未知动作")
	}
	if node.ValuePath != "" {
		if node.Action != "set_variable" && node.Action != workflowCollectionAction {
			return errors.New("事件字段映射仅用于变量值")
		}
		var command workflowCollectionCommand
		fields := workflowVariableFields(node.Action, false)
		if !uniqueWorkflowFields(payload, fields) || decodeWorkflowPayload(payload, &command) != nil || command.Value != nil {
			return errors.New("变量字段映射需要固定变量参数并留空 value")
		}
		examples := map[automation.VariableType]string{"string": `""`, "number": "0", "bool": "false", "null": "null", "array": "[]", "object": "{}"}
		command.Value = json.RawMessage(examples[command.Type])
		payload, _ = json.Marshal(command)
	}
	fixed := node.Action == workflowCollectionAction || node.Action == "appearance" || node.Action == "webhook" || node.Action == workflowSnapshotAction || node.Action == workflowMQTTPublishAction || node.Action == workflowGBPlaybackAction
	if (len(payload) != 0 || fixed) && validateWorkflowAction(node.Action, payload, custom...) != nil {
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
		if deployment := state.Imported; deployment != nil {
			validSource := deployment.Inline && deployment.File == "" || !deployment.Inline && config.ValidWorkflowSetFile(deployment.File)
			if digest, err := hex.DecodeString(deployment.Digest); err != nil || len(digest) != 32 || !validSource || deployment.Revision == 0 || deployment.Revision > state.Current.Revision {
				return nil, errors.New("工作流部署记录无效")
			}
		}
		prior := state.Current.Revision
		for _, archived := range state.History {
			if archived.Revision == 0 || archived.Revision >= prior || len(archived.Graphs) > workflowGraphLimit || archived.Saved.IsZero() {
				return nil, errors.New("工作流历史版本无效")
			}
			prior = archived.Revision
		}
	}
	state.programs, err = compileEditorGraphs(state.Current.Graphs, s.availableScopes()...)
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
	if r.URL.Query().Has("script_revision") {
		s.workflowScriptRevision(w, r)
		return
	}
	if mode := r.URL.Query().Get("set"); mode != "" {
		switch {
		case r.Method == http.MethodGet && mode == "export":
			s.exportWorkflowSet(w)
		case r.Method == http.MethodPost:
			if mode == "preview" || mode == "apply" {
				auditWorkflowOperation(w, "set_"+mode)
			}
			s.importWorkflowSet(w, r)
		default:
			fail(w, http.StatusBadRequest, "不支持此工作流集合操作")
		}
		return
	}
	if r.Method == http.MethodGet {
		s.workflowMu.Lock()
		state, err := s.graphStateLocked()
		deployment := s.workflowDeployment
		s.workflowMu.Unlock()
		if err != nil {
			fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
			return
		}
		versions := make([]workflowGraphRevision, 0, len(state.History))
		for _, version := range state.History {
			versions = append(versions, workflowGraphRevision{Revision: version.Revision, Saved: version.Saved})
		}
		result := map[string]any{"current": state.Current, "versions": versions, "automatic": s.gateway != nil}
		if deployment.File != "" || deployment.Inline {
			result["deployment"] = deployment
		}
		respond(w, http.StatusOK, result)
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许工作台同源 JSON 提交")
		return
	}
	decoder := json.NewDecoder(commandBody(w, r, workflowGraphRequestLimit))
	decoder.DisallowUnknownFields()
	var command workflowGraphCommand
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "请检查工作流命令和请求大小")
		return
	}
	auditWorkflowOperation(w, command.Operation)
	if command.Operation != "debug" && command.Step != nil {
		fail(w, http.StatusBadRequest, "仅单步调试允许 step 字段")
		return
	}
	if command.RecordID != "" && command.Operation != "replay" {
		fail(w, http.StatusBadRequest, "仅隔离回放允许 record_id")
		return
	}
	if command.InitialHot != nil && command.Operation != "debug" && command.Operation != "simulate" {
		fail(w, http.StatusBadRequest, "滞回初始状态仅用于单步调试和模拟")
		return
	}
	if command.Inspect && command.Operation != "simulate" {
		fail(w, http.StatusBadRequest, "步骤中间值仅用于自备样本模拟")
		return
	}
	if command.SampleAt != nil && (command.Operation != "simulate" && command.Operation != "debug" && command.Operation != "schedule_preview" ||
		command.SampleAt.UTC().Year() < 1970 || command.SampleAt.UTC().Year() > 2199) {
		fail(w, http.StatusBadRequest, "模拟时间仅用于模拟、调试和日历预览，UTC 年份须为 1970 至 2199")
		return
	}
	if command.YAML != "" && command.Operation != "import_yaml" {
		fail(w, http.StatusBadRequest, "仅导入时允许 yaml 字段")
		return
	}
	switch command.Operation {
	case "import_yaml", "export_yaml":
		s.workflowYAMLPreview(w, command)
	case "restore_preview":
		s.previewWorkflowRestore(w, command)
	case "simulate", "debug", "replay", "schedule_preview":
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
		if command.Operation == "replay" {
			s.replayWorkflow(w, ctx, command)
			return
		}
		at := time.Now().UTC()
		if command.SampleAt != nil {
			at = command.SampleAt.UTC()
		}
		if command.Operation == "debug" {
			s.debugWorkflowStep(w, ctx, command, at)
			return
		}
		if command.Graph == nil || command.ID != "" || command.EventID != "" || command.RestoreRevision != 0 ||
			command.Revision != nil && (command.Operation != "simulate" || !slices.ContainsFunc(command.Graph.Nodes, func(node automation.GraphNode) bool { return node.ActionRef != nil })) {
			fail(w, http.StatusBadRequest, "模拟需要一个完整的工作流定义")
			return
		}
		if command.Operation == "schedule_preview" {
			if command.Payload != nil || command.Graph.Alert != nil || command.Graph.IntervalSeconds == 0 && command.Graph.Schedule == nil {
				fail(w, http.StatusBadRequest, "仅固定周期或日历工作流支持预览未来时间")
				return
			}
			previewWorkflowSchedule(w, ctx, *command.Graph, at)
			return
		}
		s.simulateWorkflowGraph(w, ctx, command, at)
	case "trigger":
		if command.Graph != nil || command.RestoreRevision != 0 || command.EventID == "" || !config.ValidWorkflowID(command.ID) {
			fail(w, http.StatusBadRequest, "执行需要工作流标识和 event_id")
			return
		}
		event := automation.WorkflowEvent{ID: command.EventID, NodeID: "graph." + command.ID, Payload: workflowEventPayload(command.Payload), Origin: "manual", AuditID: workflowAuditID(w)}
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

// Only fetch the selected inline script. The regular history listing stays
// metadata-only, and callers never need to restore a version to compare it.
func (s *Server) workflowScriptRevision(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	revision, err := strconv.ParseUint(query.Get("script_revision"), 10, 64)
	workflow, step := query.Get("workflow"), query.Get("step")
	if r.Method != http.MethodGet || len(query) != 3 || len(query["script_revision"]) != 1 ||
		len(query["workflow"]) != 1 || len(query["step"]) != 1 || err != nil || revision == 0 ||
		!config.ValidWorkflowID(workflow) || step == "" || len(step) > 48 {
		fail(w, http.StatusBadRequest, "请指定工作流、脚本步骤和版本")
		return
	}
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	s.workflowMu.Unlock()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	script := inlineWorkflowScript(state.graphAt(workflow, revision), step)
	if script == "" {
		fail(w, http.StatusNotFound, "此版本已淘汰或未包含同名内联脚本")
		return
	}
	respond(w, http.StatusOK, map[string]string{"script": script})
}

func (s *Server) simulateWorkflowGraph(w http.ResponseWriter, ctx context.Context, command workflowGraphCommand, at time.Time) {
	compiler, err := s.workflowDraftCompiler(command.Graph.Nodes)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if command.Revision != nil && *command.Revision != compiler.revision {
		s.workflowError(w, errWorkflowRevision)
		return
	}
	program, err := compileEditorGraph(compiler, *command.Graph, s.availableScopes())
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	payload := workflowEventPayload(command.Payload)
	for id := range command.InitialHot {
		if program.hysteresisBits[id] == 0 {
			fail(w, http.StatusBadRequest, "初始状态只能指定当前图中的滞回步骤")
			return
		}
	}
	initialHot := func(id string, _ automation.WorkflowHysteresis, _ automation.WorkflowHysteresisZone) (bool, error) {
		return command.InitialHot[id], nil
	}
	if command.Inspect {
		trace, steps, err := program.InspectSample(ctx, payload, at, s.validateWorkflowStep, initialHot)
		auditWorkflowCheck(w, err)
		respond(w, http.StatusOK, map[string]any{"trace": trace, "steps": steps, "valid": err == nil, "side_effects": false, "sample_at": at})
		return
	}
	trace, err := program.WalkWithHysteresis(ctx, payload, at, s.validateWorkflowStep, initialHot)
	auditWorkflowCheck(w, err)
	respond(w, http.StatusOK, map[string]any{"trace": trace, "valid": err == nil, "side_effects": false, "sample_at": at})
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
		archived := state.archivedRevision(command.RestoreRevision)
		if archived == nil {
			fail(w, http.StatusNotFound, "工作流历史版本不存在")
			return
		}
		graphs = archived.Graphs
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
	programs, err := compileEditorGraphs(graphs, s.availableScopes()...)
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
	if revision != state.Current.Revision {
		w.Header().Set("X-Workflow-Reason", "revision")
		fail(w, http.StatusConflict, "工作流版本已更新，请刷新后重试")
		return nil, false
	}
	if state.Current.Revision >= math.MaxUint64-1 {
		fail(w, http.StatusConflict, "工作流版本号已达到上限")
		return nil, false
	}
	return state, true
}

func prepareWorkflowRevision(w http.ResponseWriter, state *workflowGraphState,
	graphs []workflowGraphDefinition, programs map[string]*workflowGraphProgram, preservePrior bool,
) (*workflowGraphState, []byte, bool) {
	next, data, err := buildWorkflowRevision(state, graphs, programs, preservePrior, state.Imported)
	if err != nil {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, errWorkflowDiskCapacity) {
			code = http.StatusRequestEntityTooLarge
		}
		fail(w, code, err.Error())
		return nil, nil, false
	}
	return next, data, true
}

var errWorkflowDiskCapacity = errors.New("工作流集合与保留版本超过存储上限")

func buildWorkflowRevision(state *workflowGraphState, graphs []workflowGraphDefinition,
	programs map[string]*workflowGraphProgram, preservePrior bool, imported *workflowFileRevision,
) (*workflowGraphState, []byte, error) {
	next := &workflowGraphState{
		Current:  workflowGraphRevision{Revision: state.Current.Revision + 1, Saved: time.Now().UTC(), Graphs: graphs},
		Imported: imported, programs: programs,
	}
	if state.Current.Revision != 0 {
		next.History = append([]workflowGraphRevision{state.Current}, state.History...)
		if len(next.History) > workflowGraphVersionLimit {
			next.History = next.History[:workflowGraphVersionLimit]
		}
	}
	data, err := json.Marshal(next)
	if err != nil {
		return nil, nil, errors.New("工作流定义无效")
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
		return nil, nil, errWorkflowDiskCapacity
	}
	return next, data, nil
}

func (s *Server) saveWorkflowRevision(w http.ResponseWriter, next *workflowGraphState, data []byte, operation, id string) bool {
	if err := s.publishWorkflowRevisionLocked(next, data, operation, id); err != nil {
		fail(w, http.StatusConflict, "无法保存工作流定义，请检查配置目录权限")
		return false
	}
	return true
}

func (s *Server) publishWorkflowRevisionLocked(next *workflowGraphState, data []byte, operation, id string) error {
	// A YAML import may have compiled before acquiring workflowMu.
	if s.variableAllowed.Load() != nil {
		if err := validateGraphNamespaces(next.Current.Graphs, s.availableScopes()); err != nil {
			return err
		}
	}
	if err := atomicPrivateWrite(s.path+workflowGraphSuffix, data); err != nil {
		return err
	}
	if operation == "save" && s.workflow != nil {
		s.cancelPendingWorkflowConsumersLocked(id, next.Current.Graphs)
	}
	s.workflowGraphs = next
	s.syncWorkflowScheduleLocked(operation, id)
	s.restrictWorkflowEvidenceLocked(next)
	return nil
}

// A provider's script or action change is equivalent to an edit of each caller. Cancel
// debounced inputs that have not started yet and leave active walks alone.
func (s *Server) cancelPendingWorkflowConsumersLocked(provider string, next []workflowGraphDefinition) {
	before := findWorkflowGraph(s.workflowGraphs.Current.Graphs, provider)
	after := findWorkflowGraph(next, provider)
	for _, graph := range next {
		for _, node := range graph.Nodes {
			script, action := node.ScriptRef, node.ActionRef
			if script != nil && script.Workflow == provider && inlineWorkflowScript(before, script.Node) != inlineWorkflowScript(after, script.Node) ||
				action != nil && action.Workflow == provider && sharedActionChanged(before, after, action.Node) {
				s.workflow.CancelPending("graph." + graph.ID)
				break
			}
		}
	}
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
	if event.Origin == "http" || event.Origin == "mqtt" {
		if definition.PersistDeliveryReceipts && event.ReceiptScope == "" {
			s.workflowMu.Unlock()
			return automation.WorkflowExecution{}, automation.ErrWorkflowNode
		}
		if err := s.prepareWorkflowDeliveryLocked(&event, definition.PersistDeliveryReceipts); err != nil {
			s.workflowMu.Unlock()
			return automation.WorkflowExecution{}, err
		}
	}
	node := automation.WorkflowNode{ID: event.NodeID, Action: "graph", Timeout: 3 * time.Second, Attempts: 1,
		Cooldown: time.Duration(definition.CooldownSeconds) * time.Second}
	if event.Origin == "manual" || event.Origin == "http" || event.Origin == "mqtt" {
		node.Debounce = time.Duration(definition.DebounceMS) * time.Millisecond
	}
	retention := time.Duration(definition.ReplayTTLSeconds) * time.Second
	retainHistory := definition.HistoryTTLSeconds > 0
	program := state.programs[id]
	execute := func(ctx context.Context, event automation.WorkflowEvent) ([]automation.WorkflowGraphTrace, error) {
		var receipts map[string]string
		recordReceipt := func(id, receipt string) {
			if receipts == nil {
				receipts = make(map[string]string)
			}
			receipts[id] = receipt
		}
		var webhookIssue string
		var snapshotIssue string
		var mqttIssue string
		var gbPlaybackIssue string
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
			if step.Action == workflowGBPlaybackAction {
				command, valid := decodeWorkflowGBPlayback(payload)
				if !valid {
					return errWorkflowPayload
				}
				if err := s.setWorkflowGBPlayback(ctx, command); err != nil {
					gbPlaybackIssue = err.Error()
					return errWorkflowActionFailed
				}
				return nil
			}
			if step.Action == workflowSnapshotAction {
				stream, valid := decodeWorkflowSnapshot(payload)
				if !valid {
					return errWorkflowPayload
				}
				receipt, err := s.captureWorkflowSnapshot(ctx, stream)
				if err != nil {
					snapshotIssue = err.Error()
					if errors.Is(err, errWorkflowSnapshotBusy) || errors.Is(err, errWorkflowSnapshotChanged) {
						return automation.ErrWorkflowRetry
					}
					return errWorkflowActionFailed
				}
				recordReceipt(step.ID, receipt)
				return nil
			}
			if step.Action == workflowMQTTPublishAction {
				command, valid := decodeWorkflowMQTTPublish(payload)
				if !valid {
					return errWorkflowPayload
				}
				receipt, err := s.gateway.PublishWorkflow(mqttclient.WorkflowNotice{
					PublishCommand: command, Graph: id, Revision: revision, Node: step.ID, Origin: event.Origin,
				})
				if errors.Is(err, mqttclient.ErrQueueFull) {
					mqttIssue = "MQTT 发送队列已满"
					return automation.ErrWorkflowRetry
				}
				if err != nil {
					mqttIssue = "MQTT 客户端离线或目标别名尚未生效"
					return errWorkflowActionFailed
				}
				recordReceipt(step.ID, receipt)
				return nil
			}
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
				recordReceipt(step.ID, receipt)
				return nil
			}
			if err := validateWorkflowAction(step.Action, payload, s.availableScopes()...); err != nil {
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
				step.Receipt = receipt
				if step.Action == "webhook" || step.Action == workflowMQTTPublishAction {
					step.Outcome = "queued"
				}
			} else if step.Action == "webhook" && step.Outcome == "failed" {
				step.Issue = webhookIssue
			} else if step.Action == workflowSnapshotAction && step.Outcome == "failed" {
				step.Issue = snapshotIssue
			} else if step.Action == workflowMQTTPublishAction && step.Outcome == "failed" {
				step.Issue = mqttIssue
			} else if step.Action == workflowGBPlaybackAction && step.Outcome == "failed" {
				step.Issue = gbPlaybackIssue
			}
		}
		if retention > 0 || retainHistory {
			s.workflowMu.Lock()
			if active := s.workflowGraphs.graphAt(id, s.workflowGraphs.Current.Revision); active != nil && s.workflowGraphs.graphAt(id, revision) != nil {
				sample := workflowReplaySample{workflowReplayRef: workflowReplayRef{
					ID: id, EventID: event.ID, Revision: revision, At: event.At, ExpiresAt: event.At.Add(retention),
				}, payload: event.Payload, previous: previous, hysteresisFailedAt: stopAt}
				if retention > 0 && active.ReplayTTLSeconds > 0 {
					sample.ExpiresAt = minWorkflowDeadline(sample.ExpiresAt, sample.At, active.ReplayTTLSeconds)
					s.workflowInput.replay.add(s.workflowSchedule.ctx, sample)
				}
				if retainHistory && active.HistoryTTLSeconds > 0 {
					s.retainWorkflowExecution(*definition, *active, event.Origin, sample, trace, err == nil)
				}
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
